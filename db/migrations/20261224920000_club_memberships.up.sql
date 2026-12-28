-- The yearly club membership (docs/club-membership.md): the year's membership
-- settings on seasons, and one club_memberships row per payment recorded.
--
-- The membership year has its own two days. seasons.end_date ends the
-- management terms and seasons.active moves at the handover, so neither says
-- who is a Year member.
--
-- Every new column is NULL on the seasons there are, and the release before
-- writes none of them. The checks over those rows come NOT VALID;
-- 20261224920100 validates them.
SET LOCAL lock_timeout = '5s';

ALTER TABLE seasons
    ADD COLUMN IF NOT EXISTS membership_starts_on DATE,
    ADD COLUMN IF NOT EXISTS membership_ends_on DATE,
    ADD COLUMN IF NOT EXISTS membership_fee_kurus INTEGER,
    ADD COLUMN IF NOT EXISTS membership_payment_note TEXT,
    ADD COLUMN IF NOT EXISTS membership_updated_by UUID,
    ADD COLUMN IF NOT EXISTS membership_updated_at TIMESTAMPTZ;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.seasons'::regclass AND conname = 'seasons_membership_check'
    ) THEN
        -- Both days and the fee are set together, or the Season has no
        -- membership year and none of the rest.
        ALTER TABLE seasons
            ADD CONSTRAINT seasons_membership_check
            CHECK (CASE
                WHEN membership_starts_on IS NULL THEN
                    num_nonnulls(membership_ends_on, membership_fee_kurus, membership_payment_note, membership_updated_by, membership_updated_at) = 0
                ELSE membership_ends_on IS NOT NULL AND membership_ends_on >= membership_starts_on
                    AND membership_fee_kurus IS NOT NULL AND membership_fee_kurus > 0
                    AND (membership_payment_note IS NULL OR (btrim(membership_payment_note) <> '' AND char_length(membership_payment_note) <= 300))
                END) NOT VALID;
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.seasons'::regclass AND conname = 'seasons_membership_updated_by_fkey'
    ) THEN
        ALTER TABLE seasons
            ADD CONSTRAINT seasons_membership_updated_by_fkey
            FOREIGN KEY (membership_updated_by) REFERENCES users (id) ON DELETE SET NULL NOT VALID;
    END IF;
    -- Two membership years never share a day. An exclusion constraint cannot
    -- come NOT VALID; no row has a membership year yet, so its index is empty,
    -- and seasons holds one row per year. The second condition is needed: a
    -- range of two NULLs covers every day.
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.seasons'::regclass AND conname = 'seasons_membership_year_excl'
    ) THEN
        ALTER TABLE seasons
            ADD CONSTRAINT seasons_membership_year_excl
            EXCLUDE USING gist (daterange(membership_starts_on, membership_ends_on, '[]') WITH &&)
            WHERE (archived_at IS NULL AND membership_starts_on IS NOT NULL);
    END IF;
END
$$;

DROP TRIGGER IF EXISTS seasons_require_active_membership_updater ON seasons;
CREATE TRIGGER seasons_require_active_membership_updater
    BEFORE INSERT OR UPDATE OF membership_updated_by ON seasons
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('membership_updated_by');

CREATE TABLE IF NOT EXISTS club_memberships (
    id UUID PRIMARY KEY,
    season_id UUID NOT NULL REFERENCES seasons (id) ON DELETE RESTRICT,
    user_id UUID REFERENCES users (id) ON DELETE SET NULL,
    -- Only while the person has no account linked.
    person_name TEXT CHECK (person_name = btrim(person_name) AND char_length(person_name) BETWEEN 1 AND 200),
    person_email TEXT CHECK (person_email = lower(btrim(person_email)) AND char_length(person_email) BETWEEN 3 AND 254),
    -- The year's fee when it was recorded.
    amount_kurus INTEGER NOT NULL CHECK (amount_kurus > 0),
    method TEXT NOT NULL CHECK (method IN ('cash', 'transfer')),
    received_by UUID REFERENCES users (id) ON DELETE SET NULL,
    received_on DATE NOT NULL,
    recorded_by UUID REFERENCES users (id) ON DELETE SET NULL,
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- The digest of the Idempotency-Key it was recorded with.
    request_hash TEXT CHECK (request_hash ~ '^[0-9a-f]{64}$'),
    linked_at TIMESTAMPTZ,
    link_source TEXT CHECK (link_source IN ('write', 'sync')),
    -- The membership the owner of this row's address already has this year.
    duplicate_of UUID REFERENCES club_memberships (id),
    cancelled_at TIMESTAMPTZ,
    cancelled_by UUID REFERENCES users (id) ON DELETE SET NULL,
    mail_sends SMALLINT NOT NULL DEFAULT 0 CHECK (mail_sends >= 0),
    mail_last_at TIMESTAMPTZ,
    -- The name and address went with their retention.
    person_expired_at TIMESTAMPTZ,
    -- The person went with their account's erasure.
    erased_at TIMESTAMPTZ,
    -- A person is known one way: the account, or a name and an address.
    CONSTRAINT club_memberships_person_check CHECK (CASE
        WHEN user_id IS NOT NULL THEN num_nonnulls(person_name, person_email, person_expired_at, erased_at) = 0
        WHEN erased_at IS NOT NULL OR person_expired_at IS NOT NULL THEN num_nonnulls(person_name, person_email) = 0
        ELSE num_nonnulls(person_name, person_email) = 2 END),
    CONSTRAINT club_memberships_link_check CHECK (
        (user_id IS NULL) = (linked_at IS NULL) AND (linked_at IS NULL) = (link_source IS NULL)),
    CONSTRAINT club_memberships_duplicate_check CHECK (
        duplicate_of IS NULL OR (person_email IS NOT NULL AND duplicate_of <> id)),
    CONSTRAINT club_memberships_cancellation_check CHECK (cancelled_at IS NOT NULL OR cancelled_by IS NULL)
);
COMMENT ON TABLE club_memberships IS
    'Yearly club memberships recorded by hand (docs/club-membership.md): never deleted; cancelled only when entered by mistake.';

-- One membership per person and year.
CREATE UNIQUE INDEX IF NOT EXISTS club_memberships_season_user_key
    ON club_memberships (season_id, user_id) WHERE cancelled_at IS NULL AND user_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS club_memberships_season_email_key
    ON club_memberships (season_id, person_email) WHERE cancelled_at IS NULL AND person_email IS NOT NULL;
-- One record per Idempotency-Key of the person who recorded it.
CREATE UNIQUE INDEX IF NOT EXISTS club_memberships_request_key
    ON club_memberships (recorded_by, request_hash) WHERE recorded_by IS NOT NULL AND request_hash IS NOT NULL;
CREATE INDEX IF NOT EXISTS club_memberships_season_idx ON club_memberships (season_id, recorded_at DESC, id);
CREATE INDEX IF NOT EXISTS club_memberships_user_idx ON club_memberships (user_id) WHERE user_id IS NOT NULL;

-- One guard per account column, so clearing one does not check the others.
DROP TRIGGER IF EXISTS club_memberships_require_active_member ON club_memberships;
CREATE TRIGGER club_memberships_require_active_member
    BEFORE INSERT OR UPDATE OF user_id ON club_memberships
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('user_id');
DROP TRIGGER IF EXISTS club_memberships_require_active_receiver ON club_memberships;
CREATE TRIGGER club_memberships_require_active_receiver
    BEFORE INSERT OR UPDATE OF received_by ON club_memberships
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('received_by');
DROP TRIGGER IF EXISTS club_memberships_require_active_recorder ON club_memberships;
CREATE TRIGGER club_memberships_require_active_recorder
    BEFORE INSERT OR UPDATE OF recorded_by ON club_memberships
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('recorded_by');
DROP TRIGGER IF EXISTS club_memberships_require_active_canceller ON club_memberships;
CREATE TRIGGER club_memberships_require_active_canceller
    BEFORE INSERT OR UPDATE OF cancelled_by ON club_memberships
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('cancelled_by');

-- A payment stays as it was recorded. What changes: the person is linked to
-- an account once, the row is cancelled once, the mails are counted, and the
-- people in it are forgotten.
CREATE OR REPLACE FUNCTION public.club_memberships_append_only()
RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    changeable CONSTANT TEXT[] := ARRAY['user_id', 'person_name', 'person_email', 'received_by', 'recorded_by', 'request_hash',
        'linked_at', 'link_source', 'duplicate_of', 'cancelled_at', 'cancelled_by', 'mail_sends', 'mail_last_at',
        'person_expired_at', 'erased_at'];
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'club memberships are never deleted'
            USING ERRCODE = '23514', CONSTRAINT = 'club_memberships_append_only';
    END IF;
    IF (to_jsonb(NEW) - changeable) IS DISTINCT FROM (to_jsonb(OLD) - changeable)
        -- These are only ever cleared.
        OR (NEW.person_name IS DISTINCT FROM OLD.person_name AND NEW.person_name IS NOT NULL)
        OR (NEW.person_email IS DISTINCT FROM OLD.person_email AND NEW.person_email IS NOT NULL)
        OR (NEW.received_by IS DISTINCT FROM OLD.received_by AND NEW.received_by IS NOT NULL)
        OR (NEW.recorded_by IS DISTINCT FROM OLD.recorded_by AND NEW.recorded_by IS NOT NULL)
        OR (NEW.request_hash IS DISTINCT FROM OLD.request_hash AND NEW.request_hash IS NOT NULL)
        -- An account is linked once, to a row that has a person and stands.
        OR (NEW.user_id IS DISTINCT FROM OLD.user_id AND NEW.user_id IS NOT NULL
            AND (OLD.person_email IS NULL OR OLD.cancelled_at IS NOT NULL))
        -- Cancelled once, for good.
        OR (OLD.cancelled_at IS NOT NULL AND (
            NEW.cancelled_at IS DISTINCT FROM OLD.cancelled_at
            OR (NEW.cancelled_by IS DISTINCT FROM OLD.cancelled_by AND NEW.cancelled_by IS NOT NULL)))
        OR (OLD.person_expired_at IS NOT NULL AND NEW.person_expired_at IS DISTINCT FROM OLD.person_expired_at)
        OR (OLD.erased_at IS NOT NULL AND NEW.erased_at IS DISTINCT FROM OLD.erased_at)
    THEN
        RAISE EXCEPTION 'club memberships are only linked, cancelled or cleared'
            USING ERRCODE = '23514', CONSTRAINT = 'club_memberships_append_only';
    END IF;
    RETURN NEW;
END
$$;

DROP TRIGGER IF EXISTS club_memberships_append_only ON club_memberships;
CREATE TRIGGER club_memberships_append_only
    BEFORE UPDATE OR DELETE ON club_memberships
    FOR EACH ROW EXECUTE FUNCTION public.club_memberships_append_only();
