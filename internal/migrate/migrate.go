package migrate

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/db"
)

type file struct {
	version int64
	name    string
}

var fingerprints = map[int64]string{
	20260916140000: `SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'users'`,
	20260916160000: `SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'events'`,
	20260916170000: `SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'tickets'`,
	20260916180000: `SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'sessions'`,
	20260916190000: `SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'competitors'`,
	20260916200000: `SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'media'`,
	20260917100000: `SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'urls'`,
	20260917110000: `SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'events' AND column_name = 'cover_image_id'`,
	20260917120000: `SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'users' AND column_name = 'school_email'`,
	20260917130000: `SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'users' AND column_name = 'sky_number'`,
	20260917140000: `SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'users' AND column_name = 'username'`,
	20260917150000: `SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'event_images'`,
	20260917160000: `SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'users' AND column_name = 'student_card_uid'`,
	20260917170000: `SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'ticket_checkins' AND column_name = 'session_id'`,
	20260917171000: `SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'event_door_staff'`,
	20260917180000: `SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'certificates'`,
	20260918180000: `SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'events' AND column_name = 'extra_form_urls'`,
	20260919120000: `SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'users' AND column_name = 'phone'`,
	20260919130000: `SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'url_hits' AND to_regclass('public.url_hits_url_id_at_idx') IS NOT NULL`,
	20260919200000: `SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'certificate_templates'`,
	20260919210000: `
		SELECT 1
		WHERE (
			SELECT count(*)
			FROM (VALUES
				('events', 'archived_at'),
				('events', 'archived_by'),
				('event_days', 'archived_at'),
				('event_days', 'archived_by'),
				('sessions', 'archived_at'),
				('sessions', 'archived_by'),
				('seasons', 'archived_at'),
				('seasons', 'archived_by'),
				('competitors', 'withdrawn_at'),
				('competitors', 'withdrawn_by'),
				('media', 'deleted_at'),
				('media', 'deleted_by'),
				('urls', 'disabled_at'),
				('urls', 'disabled_by')
			) AS expected(table_name, column_name)
			JOIN information_schema.columns actual
			  ON actual.table_schema = 'public'
			 AND actual.table_name = expected.table_name
			 AND actual.column_name = expected.column_name
		) = 14
		AND (
			SELECT count(*)
			FROM (VALUES
				('events_current_owner_team_idx'),
				('event_days_current_event_idx'),
				('sessions_current_event_day_idx'),
				('seasons_current_start_date_idx'),
				('competitors_current_event_idx'),
				('competitors_current_user_idx'),
				('media_current_created_at_idx'),
				('urls_current_created_by_idx')
			) AS expected(index_name)
			JOIN pg_indexes actual
			  ON actual.schemaname = 'public'
			 AND actual.indexname = expected.index_name
		) = 8`,
	20260919211000: `
		SELECT 1
		WHERE (
			SELECT count(*)
			FROM (VALUES
				('blob_purge_started_at'),
				('blob_purged_at'),
				('blob_purge_checked_at')
			) AS expected(column_name)
			JOIN information_schema.columns actual
			  ON actual.table_schema = 'public'
			 AND actual.table_name = 'media'
			 AND actual.column_name = expected.column_name
		) = 3
		AND to_regclass('public.media_blob_purge_candidates_idx') IS NOT NULL
		AND (
			SELECT count(DISTINCT actual.trigger_name)
			FROM (VALUES
				('events_require_current_cover_media'),
				('event_images_require_current_media'),
				('users_require_current_profile_media'),
				('certificate_templates_require_current_media'),
				('certificate_template_versions_require_current_media')
			) AS expected(trigger_name)
			JOIN information_schema.triggers actual
			  ON actual.trigger_schema = 'public'
			 AND actual.trigger_name = expected.trigger_name
		) = 5`,
	20260920010000: `
			SELECT 1
			WHERE (
			SELECT count(*)
			FROM (VALUES
				('account_state'),
				('deletion_requested_at'),
				('anonymized_at')
			) AS expected(column_name)
			JOIN information_schema.columns actual
			  ON actual.table_schema = 'public'
			 AND actual.table_name = 'users'
			 AND actual.column_name = expected.column_name
			) = 3
			AND EXISTS (
				SELECT 1 FROM information_schema.columns
				WHERE table_schema = 'public' AND table_name = 'users' AND column_name = 'account_state'
				  AND is_nullable = 'NO' AND column_default = '''active''::text'
			)
			AND to_regclass('public.account_deletion_requests') IS NOT NULL
			AND to_regclass('public.account_deletion_steps') IS NOT NULL
			AND to_regclass('public.account_deletion_outbox') IS NOT NULL
			AND to_regclass('public.media_upload_staging') IS NOT NULL
			AND (
				SELECT count(*) FROM (VALUES
					('object_key', 'text', 'NO'),
					('subject_id', 'uuid', 'NO'),
					('cleanup_after', 'timestamptz', 'NO'),
					('attempt_count', 'int4', 'NO'),
					('last_error_code', 'text', 'NO'),
					('created_at', 'timestamptz', 'NO')
				) expected(column_name, udt_name, is_nullable)
				JOIN information_schema.columns actual
				  ON actual.table_schema='public'
				 AND actual.table_name='media_upload_staging'
				 AND actual.column_name=expected.column_name
				 AND actual.udt_name=expected.udt_name
				 AND actual.is_nullable=expected.is_nullable
			) = 6
			AND (
				SELECT count(*) FROM (VALUES ('lease_token'), ('profile_media_id')) expected(column_name)
				JOIN information_schema.columns actual
				  ON actual.table_schema = 'public'
				 AND actual.table_name = 'account_deletion_requests'
				 AND actual.column_name = expected.column_name
				 AND actual.udt_name = 'uuid'
				 AND actual.is_nullable = 'YES'
			) = 2
			AND (
				SELECT count(*)
				FROM (VALUES ('competitors', 'user_id'), ('media', 'uploaded_by')) expected(table_name, column_name)
				JOIN pg_attribute attribute
				  ON attribute.attrelid = to_regclass('public.' || expected.table_name)
				 AND attribute.attname = expected.column_name
				 AND NOT attribute.attnotnull
				JOIN pg_constraint foreign_key
				  ON foreign_key.conrelid = attribute.attrelid
				 AND foreign_key.contype = 'f'
				 AND attribute.attnum = ANY(foreign_key.conkey)
				 AND cardinality(foreign_key.conkey) = 1
				 AND foreign_key.confrelid = 'public.users'::regclass
				 AND foreign_key.confdeltype = 'n'
			) = 2
			AND (
				SELECT count(*) FROM (VALUES
					('users', 'users_account_state_check', 'c', 'CHECK ((account_state = ANY (ARRAY[''active''::text, ''deletion_pending''::text, ''anonymized''::text])))'),
					('account_deletion_requests', 'account_deletion_requests_pkey', 'p', 'PRIMARY KEY (id)'),
					('account_deletion_requests', 'account_deletion_requests_subject_id_key', 'u', 'UNIQUE (subject_id)'),
					('account_deletion_requests', 'account_deletion_requests_requested_by_fkey', 'f', 'FOREIGN KEY (requested_by) REFERENCES users(id) ON DELETE SET NULL'),
					('account_deletion_requests', 'account_deletion_requests_status_check', 'c', 'CHECK ((status = ANY (ARRAY[''pending''::text, ''processing''::text, ''completed''::text, ''manual_intervention''::text])))'),
					('account_deletion_requests', 'account_deletion_requests_attempt_count_check', 'c', 'CHECK ((attempt_count >= 0))'),
					('account_deletion_steps', 'account_deletion_steps_pkey', 'p', 'PRIMARY KEY (request_id, step)'),
					('account_deletion_steps', 'account_deletion_steps_request_id_fkey', 'f', 'FOREIGN KEY (request_id) REFERENCES account_deletion_requests(id) ON DELETE CASCADE'),
					('account_deletion_steps', 'account_deletion_steps_step_check', 'c', 'CHECK ((step = ANY (ARRAY[''disable_identity''::text, ''logout_sessions''::text, ''anonymize_core''::text, ''erase_profile_media''::text, ''erase_staged_uploads''::text, ''delete_identity''::text])))'),
					('account_deletion_outbox', 'account_deletion_outbox_pkey', 'p', 'PRIMARY KEY (id)'),
					('account_deletion_outbox', 'account_deletion_outbox_request_id_key', 'u', 'UNIQUE (request_id)'),
					('account_deletion_outbox', 'account_deletion_outbox_request_id_fkey', 'f', 'FOREIGN KEY (request_id) REFERENCES account_deletion_requests(id) ON DELETE CASCADE'),
					('account_deletion_outbox', 'account_deletion_outbox_event_type_check', 'c', 'CHECK ((event_type = ''account.deletion_requested''::text))'),
					('account_deletion_outbox', 'account_deletion_outbox_attempt_count_check', 'c', 'CHECK ((attempt_count >= 0))'),
					('media_upload_staging', 'media_upload_staging_pkey', 'p', 'PRIMARY KEY (object_key)'),
					('media_upload_staging', 'media_upload_staging_attempt_count_check', 'c', 'CHECK ((attempt_count >= 0))')
				) expected(table_name, constraint_name, constraint_type, expected_definition)
				JOIN pg_constraint actual
				  ON actual.conrelid = to_regclass('public.' || expected.table_name)
				 AND actual.conname = expected.constraint_name
				 AND actual.contype = expected.constraint_type::char
				 AND pg_get_constraintdef(actual.oid) = expected.expected_definition
			) = 16
			AND (
				SELECT count(*) FROM (VALUES
					('users_account_state_idx', '(account_state, updated_at)', ARRAY[]::text[]),
					('account_deletion_requests_claim_idx', '(next_attempt_at, created_at)', ARRAY['WHERE','pending','processing']::text[]),
					('account_deletion_outbox_pending_idx', '(available_at, created_at)', ARRAY['WHERE','published_at','IS NULL']::text[]),
					('media_upload_staging_cleanup_idx', '(cleanup_after, created_at)', ARRAY[]::text[]),
					('media_upload_staging_subject_idx', '(subject_id, cleanup_after, created_at)', ARRAY[]::text[])
				) expected(index_name, key_fragment, required_fragments)
				JOIN pg_indexes actual
				  ON actual.schemaname = 'public'
				 AND actual.indexname = expected.index_name
				 AND position(expected.key_fragment IN actual.indexdef) > 0
				 AND NOT EXISTS (
					SELECT 1 FROM unnest(expected.required_fragments) fragment
					WHERE position(fragment IN actual.indexdef) = 0
				 )
			) = 5
			AND EXISTS (
				SELECT 1
				FROM pg_proc actual
				JOIN pg_namespace namespace ON namespace.oid=actual.pronamespace
				WHERE namespace.nspname='public'
				  AND actual.proname='require_active_account_reference'
				  AND actual.prorettype='trigger'::regtype
				  AND actual.pronargs=0
				  AND actual.prolang=(SELECT oid FROM pg_language WHERE lanname='plpgsql')
				  AND btrim(regexp_replace(actual.prosrc, '[[:space:]]+', ' ', 'g')) =
				      btrim(regexp_replace($guard$
DECLARE
    column_name TEXT;
    candidate_subject UUID;
    subject_ids UUID[] := ARRAY[]::UUID[];
BEGIN
    FOREACH column_name IN ARRAY TG_ARGV LOOP
        candidate_subject := NULLIF(to_jsonb(NEW)->>column_name, '')::UUID;
        IF candidate_subject IS NOT NULL THEN
            subject_ids := array_append(subject_ids, candidate_subject);
        END IF;
    END LOOP;

    SELECT COALESCE(array_agg(DISTINCT value ORDER BY value), ARRAY[]::UUID[])
    INTO subject_ids
    FROM unnest(subject_ids) AS value;

    FOREACH candidate_subject IN ARRAY subject_ids LOOP
        PERFORM pg_advisory_xact_lock(hashtextextended(candidate_subject::TEXT, 6001410475649093715));
        IF NOT EXISTS (
            SELECT 1 FROM public.users WHERE id = candidate_subject AND account_state = 'active'
        ) OR EXISTS (
            SELECT 1 FROM public.account_deletion_requests WHERE subject_id = candidate_subject
        ) THEN
            RAISE EXCEPTION 'account subject is not active'
                USING ERRCODE = '23514', CONSTRAINT = 'active_account_reference';
        END IF;
    END LOOP;
    RETURN NEW;
END
$guard$, '[[:space:]]+', ' ', 'g'))
			)
			AND (
				SELECT count(*)
				FROM (VALUES
					('tickets_require_active_owner', 'tickets', 23, ARRAY['owner_id']::text[], ARRAY['owner_id']::text[]),
					('competitors_require_active_subject', 'competitors', 23, ARRAY['user_id','withdrawn_at','withdrawn_by']::text[], ARRAY['user_id','withdrawn_by']::text[]),
					('media_require_active_uploader', 'media', 23, ARRAY['uploaded_by']::text[], ARRAY['uploaded_by']::text[]),
					('media_upload_staging_require_active_subject', 'media_upload_staging', 23, ARRAY['subject_id']::text[], ARRAY['subject_id']::text[]),
					('certificates_require_active_owner', 'certificates', 23, ARRAY['owner_id']::text[], ARRAY['owner_id']::text[]),
					('urls_require_active_creator', 'urls', 23, ARRAY['created_by']::text[], ARRAY['created_by']::text[]),
					('url_hits_require_active_subject', 'url_hits', 23, ARRAY['user_id']::text[], ARRAY['user_id']::text[]),
					('event_door_staff_require_active_subject', 'event_door_staff', 23, ARRAY['user_id']::text[], ARRAY['user_id']::text[]),
					('events_require_active_archiver', 'events', 23, ARRAY['archived_by']::text[], ARRAY['archived_by']::text[]),
					('event_days_require_active_archiver', 'event_days', 23, ARRAY['archived_by']::text[], ARRAY['archived_by']::text[]),
					('sessions_require_active_archiver', 'sessions', 23, ARRAY['archived_by']::text[], ARRAY['archived_by']::text[]),
					('seasons_require_active_archiver', 'seasons', 23, ARRAY['archived_by']::text[], ARRAY['archived_by']::text[]),
					('media_require_active_deleter', 'media', 23, ARRAY['deleted_by']::text[], ARRAY['deleted_by']::text[]),
					('urls_require_active_disabler', 'urls', 23, ARRAY['disabled_by']::text[], ARRAY['disabled_by']::text[]),
					('certificate_templates_require_active_creator', 'certificate_templates', 23, ARRAY['created_by']::text[], ARRAY['created_by']::text[]),
					('certificate_template_versions_require_active_publisher', 'certificate_template_versions', 23, ARRAY['published_by']::text[], ARRAY['published_by']::text[]),
					('certificate_template_bindings_require_active_updater', 'certificate_template_bindings', 23, ARRAY['updated_by']::text[], ARRAY['updated_by']::text[]),
					('certificate_event_state_require_active_finalizer', 'certificate_event_state', 23, ARRAY['attendance_finalized_by']::text[], ARRAY['attendance_finalized_by']::text[]),
					('certificate_batches_require_active_requester', 'certificate_batches', 23, ARRAY['requested_by']::text[], ARRAY['requested_by']::text[]),
					('account_deletion_requests_require_active_subject', 'account_deletion_requests', 7, ARRAY[]::text[], ARRAY['subject_id','requested_by']::text[]),
					('account_deletion_requests_require_active_requester', 'account_deletion_requests', 19, ARRAY['requested_by']::text[], ARRAY['requested_by']::text[])
				) expected(trigger_name, table_name, trigger_type, update_columns, argument_fragments)
				JOIN pg_trigger actual
				  ON actual.tgrelid=to_regclass('public.' || expected.table_name)
				 AND actual.tgname=expected.trigger_name
				 AND actual.tgtype=expected.trigger_type
				 AND actual.tgenabled='O'
				 AND actual.tgqual IS NULL
				 AND NOT actual.tgisinternal
				JOIN pg_proc trigger_function
				  ON trigger_function.oid=actual.tgfoid
				 AND trigger_function.oid=to_regprocedure('public.require_active_account_reference()')
				WHERE actual.tgattr::text = COALESCE((
					SELECT string_agg(attribute.attnum::text, ' ' ORDER BY column_name.ordinal)
					FROM unnest(expected.update_columns) WITH ORDINALITY column_name(name, ordinal)
					JOIN pg_attribute attribute
					  ON attribute.attrelid=actual.tgrelid
					 AND attribute.attname=column_name.name
				), '')
				  AND encode(actual.tgargs, 'hex') = COALESCE((
					SELECT string_agg(encode(convert_to(argument.value, 'UTF8'), 'hex') || '00', '' ORDER BY argument.ordinal)
					FROM unnest(expected.argument_fragments) WITH ORDINALITY argument(value, ordinal)
				  ), '')
			) = 21
			AND NOT EXISTS (
				SELECT 1 FROM pg_trigger
				WHERE tgrelid='public.competitors'::regclass
				  AND tgname='competitors_require_active_withdrawer'
				  AND NOT tgisinternal
			)`,
	20260920120000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema='public' AND table_name='account_deletion_requests'
			  AND column_name='platform_blocked_at' AND udt_name='timestamptz' AND is_nullable='YES'
		)
		AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema='public' AND table_name='account_deletion_outbox'
			  AND column_name='available_at' AND column_default='''infinity''::timestamp with time zone'
		)
		AND EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE schemaname='public' AND indexname='account_deletion_requests_claim_idx'
			  AND indexdef LIKE '%(next_attempt_at, created_at)%'
			  AND indexdef LIKE '%platform_blocked_at IS NOT NULL%'
			  AND indexdef LIKE '%status = ANY%pending%processing%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE schemaname='public' AND indexname='account_deletion_requests_projection_idx'
			  AND indexdef LIKE '%(created_at, id)%'
			  AND indexdef LIKE '%platform_blocked_at IS NULL%'
		)`,
	20260920130000: `
		SELECT 1
		WHERE to_regclass('public.account_deletion_self_intakes') IS NOT NULL
		AND (
			SELECT count(*)
			FROM (VALUES
				('request_id', 'uuid', 'NO'),
				('idempotency_key_hash', 'bytea', 'NO'),
				('receipt_lookup_hash', 'bytea', 'NO'),
				('receipt_hash', 'bytea', 'NO'),
				('receipt_expires_at', 'timestamptz', 'NO'),
				('receipt_revoked_at', 'timestamptz', 'YES'),
				('created_at', 'timestamptz', 'NO')
			) expected(column_name, udt_name, is_nullable)
			JOIN information_schema.columns actual
			  ON actual.table_schema='public'
			 AND actual.table_name='account_deletion_self_intakes'
			 AND actual.column_name=expected.column_name
			 AND actual.udt_name=expected.udt_name
			 AND actual.is_nullable=expected.is_nullable
		) = 7
		AND (
			SELECT count(*)
			FROM information_schema.columns
			WHERE table_schema='public'
			  AND table_name='account_deletion_self_intakes'
		) = 7
		AND EXISTS (
			SELECT 1
			FROM information_schema.columns
			WHERE table_schema='public'
			  AND table_name='account_deletion_self_intakes'
			  AND column_name='created_at'
			  AND column_default='now()'
		)
		AND (
			SELECT count(*)
			FROM (VALUES
				('account_deletion_self_intakes_pkey', 'p', 'PRIMARY KEY (request_id)'),
				('account_deletion_self_intakes_request_id_fkey', 'f', 'FOREIGN KEY (request_id) REFERENCES account_deletion_requests(id)'),
				('account_deletion_self_intakes_idempotency_key_hash_key', 'u', 'UNIQUE (idempotency_key_hash)'),
				('account_deletion_self_intakes_receipt_lookup_hash_key', 'u', 'UNIQUE (receipt_lookup_hash)'),
				('account_deletion_self_intakes_idempotency_key_hash_check', 'c', 'CHECK ((octet_length(idempotency_key_hash) = 32))'),
				('account_deletion_self_intakes_receipt_lookup_hash_check', 'c', 'CHECK ((octet_length(receipt_lookup_hash) = 32))'),
				('account_deletion_self_intakes_receipt_hash_check', 'c', 'CHECK ((octet_length(receipt_hash) = 32))'),
				('account_deletion_self_intakes_expiry_check', 'c', 'CHECK ((receipt_expires_at > created_at))'),
				('account_deletion_self_intakes_revocation_check', 'c', 'CHECK (((receipt_revoked_at IS NULL) OR (receipt_revoked_at >= created_at)))')
			) expected(name, kind, definition)
			JOIN pg_constraint actual
			  ON actual.conrelid=to_regclass('public.account_deletion_self_intakes')
			 AND actual.conname=expected.name
			 AND actual.contype=expected.kind::"char"
			 AND pg_get_constraintdef(actual.oid)=expected.definition
		) = 9
		AND EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE schemaname='public'
			  AND indexname='account_deletion_self_intakes_expiry_idx'
			  AND indexdef LIKE '%(receipt_expires_at, request_id)%'
			  AND indexdef LIKE '%receipt_revoked_at IS NULL%'
		)`,
	20260922100000: `
		SELECT 1
		WHERE (
			SELECT count(*)
			FROM (VALUES ('utm_source'), ('utm_medium'), ('utm_campaign'), ('utm_term'), ('utm_content')) AS expected(column_name)
			JOIN information_schema.columns actual
			  ON actual.table_schema = 'public'
			 AND actual.table_name = 'url_hits'
			 AND actual.column_name = expected.column_name
		) = 5`,
	20260925100000: `SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'users' AND column_name = 'ytu_linked'`,
	// The service erasure steps. SkyNotify's step is erase_skymail in this
	// migration's file and erase_skynotify since 20261125210000 renamed it
	// (ADR 0091): the check finds either, so it holds right after this file
	// ran and on a schema the rename reached.
	20260925120000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema='public' AND table_name='account_deletion_steps'
			  AND column_name='counts' AND data_type='jsonb'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid=to_regclass('public.account_deletion_steps')
			  AND conname='account_deletion_steps_counts_check'
			  AND pg_get_constraintdef(oid) LIKE '%jsonb_typeof(counts)%object%'
		)
		AND (
			SELECT count(*) FROM pg_constraint, unnest(ARRAY['erase_cms','erase_forms']) AS step(name)
			WHERE conrelid=to_regclass('public.account_deletion_steps')
			  AND conname='account_deletion_steps_step_check'
			  AND pg_get_constraintdef(oid) LIKE '%''' || step.name || '''%'
		) = 2
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid=to_regclass('public.account_deletion_steps')
			  AND conname='account_deletion_steps_step_check'
			  AND (pg_get_constraintdef(oid) LIKE '%''erase_skynotify''%'
			    OR pg_get_constraintdef(oid) LIKE '%''erase_skymail''%')
		)`,
	20260925180000: `
		SELECT 1
		WHERE (
			SELECT count(*)
			FROM (VALUES
				('media', 'serving_policy_applied'),
				('certificate_template_versions', 'asset_serving_policy_applied')
			) AS expected(table_name, column_name)
			JOIN information_schema.columns actual
			  ON actual.table_schema = 'public'
			 AND actual.table_name = expected.table_name
			 AND actual.column_name = expected.column_name
		) = 2
		AND to_regclass('public.media_serving_policy_pending_idx') IS NOT NULL
		AND to_regclass('public.certificate_template_versions_asset_serving_pending_idx') IS NOT NULL`,
	20260926090000: `
		SELECT 1 FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'media' AND column_name = 'purpose'
		  AND data_type = 'text' AND is_nullable = 'NO' AND column_default = '''legacy''::text'`,
	20260926113000: `
		SELECT 1
		WHERE to_regclass('public.url_retired_aliases') IS NOT NULL
		  AND to_regclass('public.urls_alias_lower_idx') IS NOT NULL`,
	20260926114000: `
		SELECT 1
		WHERE (
			SELECT count(*)
			FROM (VALUES ('form_id'), ('event_id'), ('label')) AS expected(column_name)
			JOIN information_schema.columns actual
			  ON actual.table_schema = 'public'
			 AND actual.table_name = 'urls'
			 AND actual.column_name = expected.column_name
		) = 3
		AND to_regclass('public.urls_current_form_idx') IS NOT NULL`,
	20260926120000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM (VALUES
				('id', 'uuid', 'NO'),
				('media_id', 'uuid', 'NO'),
				('owner_service', 'text', 'NO'),
				('owner_type', 'text', 'NO'),
				('role', 'text', 'NO'),
				('created_at', 'timestamptz', 'NO')
			) expected(column_name, udt_name, is_nullable)
			JOIN information_schema.columns actual
			  ON actual.table_schema = 'public'
			 AND actual.table_name = 'media_attachments'
			 AND actual.column_name = expected.column_name
			 AND actual.udt_name = expected.udt_name
			 AND actual.is_nullable = expected.is_nullable
		) = 6
		-- uuid as created here; text once 20260926121000 has run.
		AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'media_attachments' AND column_name = 'owner_id'
			  AND udt_name IN ('uuid', 'text') AND is_nullable = 'NO'
		)
		AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'media' AND column_name = 'status'
			  AND data_type = 'text' AND is_nullable = 'NO' AND column_default = '''pending''::text'
		)
		AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'media' AND column_name = 'expires_at'
			  AND udt_name = 'timestamptz' AND is_nullable = 'YES'
		)
		AND NOT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'media' AND column_name = 'attached'
		)
		AND (
			SELECT count(*) FROM (VALUES
				('media', 'media_status_check', 'c'),
				('media_attachments', 'media_attachments_pkey', 'p'),
				('media_attachments', 'media_attachments_link_key', 'u'),
				('media_attachments', 'media_attachments_media_id_fkey', 'f')
			) expected(table_name, constraint_name, constraint_type)
			JOIN pg_constraint actual
			  ON actual.conrelid = to_regclass('public.' || expected.table_name)
			 AND actual.conname = expected.constraint_name
			 AND actual.contype = expected.constraint_type::"char"
		) = 4
		AND to_regclass('public.media_attachments_owner_idx') IS NOT NULL
		AND EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE schemaname = 'public' AND indexname = 'media_expiry_idx'
			  AND indexdef LIKE '%(expires_at, id)%'
			  AND indexdef LIKE '%expires_at IS NOT NULL%'
		)
		AND (
			SELECT count(*) FROM (VALUES
				('media_attachments', 'media_attachments_require_current_media', 'require_current_attached_media'),
				('media_attachments', 'media_attachments_status_insert', 'media_attachment_status'),
				('media_attachments', 'media_attachments_status_update', 'media_attachment_status'),
				('media_attachments', 'media_attachments_status_delete', 'media_attachment_status'),
				('events', 'events_media_attachments_insert', 'sync_core_media_attachments'),
				('events', 'events_media_attachments_update', 'sync_core_media_attachments'),
				('events', 'events_media_attachments_delete', 'sync_core_media_attachments'),
				('event_images', 'event_images_media_attachments_insert', 'sync_core_media_attachments'),
				('event_images', 'event_images_media_attachments_update', 'sync_core_media_attachments'),
				('event_images', 'event_images_media_attachments_delete', 'sync_core_media_attachments'),
				('users', 'users_media_attachments_insert', 'sync_core_media_attachments'),
				('users', 'users_media_attachments_update', 'sync_core_media_attachments'),
				('users', 'users_media_attachments_delete', 'sync_core_media_attachments'),
				('certificate_templates', 'certificate_templates_media_attachments_insert', 'sync_core_media_attachments'),
				('certificate_templates', 'certificate_templates_media_attachments_update', 'sync_core_media_attachments'),
				('certificate_templates', 'certificate_templates_media_attachments_delete', 'sync_core_media_attachments'),
				('certificate_template_versions', 'certificate_template_versions_media_attachments_insert', 'sync_core_media_attachments'),
				('certificate_template_versions', 'certificate_template_versions_media_attachments_update', 'sync_core_media_attachments'),
				('certificate_template_versions', 'certificate_template_versions_media_attachments_delete', 'sync_core_media_attachments')
			) expected(table_name, trigger_name, function_name)
			JOIN pg_trigger actual
			  ON actual.tgrelid = to_regclass('public.' || expected.table_name)
			 AND actual.tgname = expected.trigger_name
			 AND actual.tgenabled = 'O'
			 AND NOT actual.tgisinternal
			JOIN pg_proc trigger_function
			  ON trigger_function.oid = actual.tgfoid
			 AND trigger_function.proname = expected.function_name
		) = 19
		AND to_regprocedure('public.core_media_links(jsonb, text, text, text)') IS NOT NULL
		AND to_regprocedure('public.certificate_layout_media_ids(jsonb, jsonb)') IS NOT NULL`,
	// The owner id is text, and core's own links compare and write their
	// owners' UUIDs as text. A rerun of 20260926120000 puts back the UUID
	// comparison; this fingerprint then fails and the migration runs again.
	20260926121000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'media_attachments' AND column_name = 'owner_id'
			  AND udt_name = 'text' AND is_nullable = 'NO'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.media_attachments')
			  AND conname = 'media_attachments_owner_id_check' AND contype = 'c'
		)
		AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'sync_core_media_attachments'
			  AND prosrc LIKE '%a.owner_id = gone.owner_id::TEXT%'
			  AND prosrc LIKE '%added.owner_id::TEXT%'
		)`,
	20260926130000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM (VALUES
				('width', 'int4'),
				('height', 'int4'),
				('size_objects', 'jsonb')
			) expected(column_name, udt_name)
			JOIN information_schema.columns actual
			  ON actual.table_schema = 'public'
			 AND actual.table_name = 'media'
			 AND actual.column_name = expected.column_name
			 AND actual.udt_name = expected.udt_name
			 AND actual.is_nullable = 'YES'
		) = 3
		AND (
			SELECT count(*) FROM pg_constraint
			WHERE conrelid = to_regclass('public.media') AND contype = 'c'
			  AND conname IN ('media_width_check', 'media_height_check', 'media_size_objects_check')
		) = 3
		AND EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE schemaname = 'public' AND indexname = 'media_size_objects_pending_idx'
			  AND indexdef LIKE '%size_objects IS NULL%'
		)`,
	// The legacy backfill's hold and the purpose check on new Media
	// attachments. A rerun of 20260926120000 puts back its status and
	// current-media functions; this fingerprint then fails and the migration
	// runs again.
	20260926161000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'media' AND column_name = 'detach_expiry_held'
			  AND data_type = 'boolean' AND is_nullable = 'NO' AND column_default = 'false'
		)
		AND to_regprocedure('public.media_purpose_fits_role(text, text, text)') IS NOT NULL
		AND to_regprocedure('public.media_role_purposes()') IS NOT NULL
		AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'media_legacy_hold' AND column_name = 'released_at'
			  AND udt_name = 'timestamptz' AND is_nullable = 'YES'
		)
		-- Its one state row: the backfill refuses to decide about the hold
		-- without it. The table is read through dynamic SQL, and only once it
		-- exists, so that the check does not fail before the migration.
		AND CASE WHEN to_regclass('public.media_legacy_hold') IS NULL THEN false
			ELSE (xpath('/row/n/text()', query_to_xml('SELECT count(*) AS n FROM public.media_legacy_hold', false, true, '')))[1]::text = '1'
		END
		AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_attachment_status' AND prosrc LIKE '%OR detach_expiry_held THEN NULL%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'require_current_attached_media'
			  AND prosrc LIKE '%FOR KEY SHARE%' AND prosrc LIKE '%media_purpose_fits_role(NEW.owner_service, NEW.role, current_purpose)%'
			  AND prosrc LIKE '%media_attachment_purpose_fits%'
		)`,
	20260926170000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM (VALUES
				('visibility', 'text', 'NO'),
				('encryption_algorithm', 'text', 'YES'),
				('wrapped_data_key', 'text', 'YES'),
				('key_version', 'int4', 'YES')
			) expected(column_name, udt_name, is_nullable)
			JOIN information_schema.columns actual
			  ON actual.table_schema = 'public'
			 AND actual.table_name = 'media'
			 AND actual.column_name = expected.column_name
			 AND actual.udt_name = expected.udt_name
			 AND actual.is_nullable = expected.is_nullable
		) = 4
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.media') AND conname = 'media_visibility_check' AND contype = 'c'
			  AND pg_get_constraintdef(oid) = ` + "'" + `CHECK ((((visibility = ''public''::text) AND (encryption_algorithm IS NULL) AND (wrapped_data_key IS NULL) AND (key_version IS NULL)) OR ((visibility = ''private''::text) AND (encryption_algorithm IS NOT NULL) AND (wrapped_data_key IS NOT NULL) AND (key_version IS NOT NULL) AND (key_version >= 1))))` + "'" + `
		)
		AND (
			SELECT count(*) FROM (VALUES
				('media_read_links', 'id', 'uuid', 'NO'),
				('media_read_links', 'media_id', 'uuid', 'NO'),
				('media_read_links', 'product', 'text', 'NO'),
				('media_read_links', 'on_behalf_of', 'uuid', 'NO'),
				('media_read_links', 'issued_at', 'timestamptz', 'NO'),
				('media_read_links', 'expires_at', 'timestamptz', 'NO'),
				('media_read_link_opens', 'link_id', 'uuid', 'NO'),
				('media_read_link_opens', 'opened_at', 'timestamptz', 'NO'),
				('media_read_link_opens', 'client_ip', 'text', 'NO')
			) expected(table_name, column_name, udt_name, is_nullable)
			JOIN information_schema.columns actual
			  ON actual.table_schema = 'public'
			 AND actual.table_name = expected.table_name
			 AND actual.column_name = expected.column_name
			 AND actual.udt_name = expected.udt_name
			 AND actual.is_nullable = expected.is_nullable
		) = 9
		AND (
			SELECT count(*) FROM (VALUES
				('media_read_links', 'media_read_links_pkey', 'p', 'PRIMARY KEY (id)'),
				('media_read_links', 'media_read_links_media_id_fkey', 'f', 'FOREIGN KEY (media_id) REFERENCES media(id)'),
				('media_read_links', 'media_read_links_expiry_check', 'c', 'CHECK ((expires_at > issued_at))'),
				('media_read_link_opens', 'media_read_link_opens_link_id_fkey', 'f', 'FOREIGN KEY (link_id) REFERENCES media_read_links(id) ON DELETE CASCADE')
			) expected(table_name, constraint_name, constraint_type, definition)
			JOIN pg_constraint actual
			  ON actual.conrelid = to_regclass('public.' || expected.table_name)
			 AND actual.conname = expected.constraint_name
			 AND actual.contype = expected.constraint_type::"char"
			 AND pg_get_constraintdef(actual.oid) = expected.definition
		) = 4
		AND to_regclass('public.media_read_links_media_idx') IS NOT NULL
		AND to_regclass('public.media_read_links_issued_idx') IS NOT NULL
		AND to_regclass('public.media_read_link_opens_link_idx') IS NOT NULL
		AND to_regclass('public.media_read_link_opens_opened_idx') IS NOT NULL`,
	// The read link names an active subject (account-lifecycle.md), like
	// every other current-identity link.
	20260926171000: `
		SELECT 1 FROM pg_trigger actual
		JOIN pg_attribute attribute
		  ON attribute.attrelid = actual.tgrelid AND attribute.attname = 'on_behalf_of'
		WHERE actual.tgrelid = to_regclass('public.media_read_links')
		  AND actual.tgname = 'media_read_links_require_active_subject'
		  AND actual.tgtype = 23
		  AND actual.tgenabled = 'O'
		  AND actual.tgqual IS NULL
		  AND NOT actual.tgisinternal
		  AND actual.tgfoid = to_regprocedure('public.require_active_account_reference()')
		  AND actual.tgattr::text = attribute.attnum::text
		  AND encode(actual.tgargs, 'hex') = encode(convert_to('on_behalf_of', 'UTF8'), 'hex') || '00'`,
	// The uploads of an account erasure hold ids only, and a request cannot
	// complete while any is left: a BEFORE UPDATE OF status row trigger
	// (tgtype 19) whose WHEN clause is the move to completed.
	20260927100000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns actual
			WHERE actual.table_schema = 'public' AND actual.table_name = 'account_deletion_media'
		) = 2
		AND (
			SELECT count(*) FROM (VALUES ('request_id'), ('media_id')) expected(column_name)
			JOIN information_schema.columns actual
			  ON actual.table_schema = 'public'
			 AND actual.table_name = 'account_deletion_media'
			 AND actual.column_name = expected.column_name
			 AND actual.udt_name = 'uuid'
			 AND actual.is_nullable = 'NO'
		) = 2
		AND (
			SELECT count(*) FROM (VALUES
				('account_deletion_media_pkey', 'p', 'PRIMARY KEY (request_id, media_id)'),
				('account_deletion_media_request_id_fkey', 'f', 'FOREIGN KEY (request_id) REFERENCES account_deletion_requests(id) ON DELETE CASCADE'),
				('account_deletion_media_media_id_fkey', 'f', 'FOREIGN KEY (media_id) REFERENCES media(id)')
			) expected(constraint_name, constraint_type, definition)
			JOIN pg_constraint actual
			  ON actual.conrelid = to_regclass('public.account_deletion_media')
			 AND actual.conname = expected.constraint_name
			 AND actual.contype = expected.constraint_type::"char"
			 AND pg_get_constraintdef(actual.oid) = expected.definition
		) = 3
		AND to_regclass('public.account_deletion_media_media_idx') IS NOT NULL
		AND EXISTS (
			SELECT 1 FROM pg_trigger actual
			JOIN pg_attribute attribute
			  ON attribute.attrelid = actual.tgrelid AND attribute.attname = 'status'
			WHERE actual.tgrelid = to_regclass('public.account_deletion_requests')
			  AND actual.tgname = 'account_deletion_requests_require_media_erased'
			  AND actual.tgtype = 19
			  AND actual.tgenabled = 'O'
			  AND NOT actual.tgisinternal
			  AND actual.tgattr::text = attribute.attnum::text
			  AND actual.tgqual IS NOT NULL
			  AND pg_get_triggerdef(actual.oid) LIKE '% FOR EACH ROW WHEN ((new.status = ''completed''::text)) EXECUTE %'
			  AND actual.tgfoid = to_regprocedure('public.require_account_deletion_media_erased()')
		)`,
	// A Direct upload's details go with the staging row of its pending
	// object: the staging sweeper and account erasure delete by that row
	// alone.
	20260928100000: `
		SELECT 1
		WHERE to_regclass('public.media_direct_uploads') IS NOT NULL
		AND (
			SELECT count(*) FROM (VALUES
				('media_direct_uploads_object_key_key', 'u', 'UNIQUE (object_key)'),
				('media_direct_uploads_object_key_fkey', 'f', 'FOREIGN KEY (object_key) REFERENCES media_upload_staging(object_key) ON DELETE CASCADE')
			) expected(constraint_name, constraint_type, definition)
			JOIN pg_constraint actual
			  ON actual.conrelid = to_regclass('public.media_direct_uploads')
			 AND actual.conname = expected.constraint_name
			 AND actual.contype = expected.constraint_type::"char"
			 AND pg_get_constraintdef(actual.oid) = expected.definition
		) = 2`,
	// The malware scan's statuses, its result, backoff and claim columns,
	// the rejections record, and the status function that keeps a scanning
	// or rejected Media's status. A rerun of an older status function (as
	// 20260926161000 writes it) fails this fingerprint and the migration
	// runs again.
	20260928140000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM (VALUES
				('media', 'scan_result', 'text', 'YES'),
				('media', 'scan_attempts', 'int4', 'NO'),
				('media', 'scan_retry_at', 'timestamptz', 'YES'),
				('media', 'scan_claim_id', 'uuid', 'YES'),
				('media', 'scan_claimed_until', 'timestamptz', 'YES'),
				('media_scan_rejections', 'media_id', 'uuid', 'NO'),
				('media_scan_rejections', 'result', 'text', 'NO'),
				('media_scan_rejections', 'signature', 'text', 'NO'),
				('media_scan_rejections', 'rejected_at', 'timestamptz', 'NO')
			) expected(table_name, column_name, udt_name, is_nullable)
			JOIN information_schema.columns actual
			  ON actual.table_schema = 'public'
			 AND actual.table_name = expected.table_name
			 AND actual.column_name = expected.column_name
			 AND actual.udt_name = expected.udt_name
			 AND actual.is_nullable = expected.is_nullable
		) = 9
		AND (
			SELECT count(*) FROM (VALUES
				('media', 'media_status_check', 'c', ARRAY[` + "'" + `CHECK ((status = ANY (ARRAY[''pending''::text, ''attached''::text, ''detached''::text, ''scanning''::text, ''rejected''::text])))` + "'" + `]),
				('media', 'media_scan_result_check', 'c', ARRAY[` + "'" + `CHECK ((((scan_result IS NULL) OR (scan_result = ANY (ARRAY[''clean''::text, ''infected''::text, ''too_large_to_scan''::text, ''lost''::text, ''scan_timeout''::text, ''integrity''::text]))) AND ((status = ''rejected''::text) = (COALESCE(scan_result, ''''::text) = ANY (ARRAY[''infected''::text, ''too_large_to_scan''::text, ''lost''::text, ''scan_timeout''::text, ''integrity''::text]))) AND ((status <> ''scanning''::text) OR (scan_result IS NULL)) AND (scan_attempts >= 0)))` + "'" + `, ` + "'" + `CHECK ((((scan_result IS NULL) OR (scan_result = ANY (ARRAY[''clean''::text, ''infected''::text, ''too_large_to_scan''::text, ''lost''::text, ''scan_timeout''::text, ''integrity''::text, ''archive_invalid''::text, ''archive_nested''::text]))) AND ((status = ''rejected''::text) = (COALESCE(scan_result, ''''::text) = ANY (ARRAY[''infected''::text, ''too_large_to_scan''::text, ''lost''::text, ''scan_timeout''::text, ''integrity''::text, ''archive_invalid''::text, ''archive_nested''::text]))) AND ((status <> ''scanning''::text) OR (scan_result IS NULL)) AND (scan_attempts >= 0)))` + "'" + `]),
				('media', 'media_scan_claim_check', 'c', ARRAY['CHECK (((scan_claim_id IS NULL) = (scan_claimed_until IS NULL)))']),
				('media_scan_rejections', 'media_scan_rejections_pkey', 'p', ARRAY['PRIMARY KEY (media_id)']),
				('media_scan_rejections', 'media_scan_rejections_media_id_fkey', 'f', ARRAY['FOREIGN KEY (media_id) REFERENCES media(id)']),
				('media_scan_rejections', 'media_scan_rejections_result_check', 'c', ARRAY[` + "'" + `CHECK ((result = ANY (ARRAY[''infected''::text, ''too_large_to_scan''::text, ''lost''::text, ''scan_timeout''::text, ''integrity''::text])))` + "'" + `, ` + "'" + `CHECK ((result = ANY (ARRAY[''infected''::text, ''too_large_to_scan''::text, ''lost''::text, ''scan_timeout''::text, ''integrity''::text, ''archive_invalid''::text, ''archive_nested''::text])))` + "'" + `])
			) expected(table_name, constraint_name, constraint_type, definitions)
			JOIN pg_constraint actual
			  ON actual.conrelid = to_regclass('public.' || expected.table_name)
			 AND actual.conname = expected.constraint_name
			 AND actual.contype = expected.constraint_type::"char"
			 -- Each constraint names the definitions it may have: the result
			 -- checks this migration writes, or those 20260928180000 writes
			 -- over them with the ZIP check's results, which hold all of
			 -- these.
			 AND pg_get_constraintdef(actual.oid) = ANY (expected.definitions)
		) = 6
		AND EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE schemaname = 'public' AND indexname = 'media_scan_due_idx'
			  AND indexdef LIKE '%(id) WHERE ((status = ANY (ARRAY[''scanning''::text, ''rejected''::text])) AND (blob_purged_at IS NULL))'
		)
		AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_attachment_status'
			  AND prosrc LIKE '%WHEN status IN (''scanning'', ''rejected'') THEN status ELSE ''attached''%'
			  AND prosrc LIKE '%(status = ''scanning'' AND expires_at IS NULL)%'
			  AND prosrc LIKE '%OR detach_expiry_held THEN NULL%'
		)`,
	// An Event's files and videos: the two link tables, the statement
	// triggers that write their Media attachments (each with its role), and
	// the role table and purpose check that know the two roles. A rerun of
	// 20260926161000 puts back the older role table and check; this
	// fingerprint then fails and the migration runs again.
	20260928160000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM (VALUES
				('event_files', 'event_id', 'uuid'),
				('event_files', 'media_id', 'uuid'),
				('event_files', 'order_index', 'int4'),
				('event_files', 'added_at', 'timestamptz'),
				('event_videos', 'event_id', 'uuid'),
				('event_videos', 'media_id', 'uuid'),
				('event_videos', 'order_index', 'int4'),
				('event_videos', 'added_at', 'timestamptz')
			) expected(table_name, column_name, udt_name)
			JOIN information_schema.columns actual
			  ON actual.table_schema = 'public'
			 AND actual.table_name = expected.table_name
			 AND actual.column_name = expected.column_name
			 AND actual.udt_name = expected.udt_name
			 AND actual.is_nullable = 'NO'
		) = 8
		AND (
			SELECT count(*) FROM (VALUES
				('event_files', 'event_files_pkey', 'p', 'PRIMARY KEY (event_id, media_id)'),
				('event_files', 'event_files_event_id_fkey', 'f', 'FOREIGN KEY (event_id) REFERENCES events(id) ON DELETE CASCADE'),
				('event_files', 'event_files_media_id_fkey', 'f', 'FOREIGN KEY (media_id) REFERENCES media(id) ON DELETE CASCADE'),
				('event_videos', 'event_videos_pkey', 'p', 'PRIMARY KEY (event_id, media_id)'),
				('event_videos', 'event_videos_event_id_fkey', 'f', 'FOREIGN KEY (event_id) REFERENCES events(id) ON DELETE CASCADE'),
				('event_videos', 'event_videos_media_id_fkey', 'f', 'FOREIGN KEY (media_id) REFERENCES media(id) ON DELETE CASCADE')
			) expected(table_name, constraint_name, constraint_type, definition)
			JOIN pg_constraint actual
			  ON actual.conrelid = to_regclass('public.' || expected.table_name)
			 AND actual.conname = expected.constraint_name
			 AND actual.contype = expected.constraint_type::"char"
			 AND pg_get_constraintdef(actual.oid) = expected.definition
		) = 6
		AND to_regclass('public.event_files_media_id_idx') IS NOT NULL
		AND to_regclass('public.event_videos_media_id_idx') IS NOT NULL
		-- Statement triggers (tgtype: 4 insert, 16 update, 8 delete) that
		-- read the links through the transition tables the function names
		-- (old_owners, new_owners), with the owner type, the role and the two
		-- columns as their arguments.
		AND (
			SELECT count(*) FROM (VALUES
				('event_files', 'event_files_media_attachments_insert', 4, NULL::TEXT, 'new_owners', 'event_file'),
				('event_files', 'event_files_media_attachments_update', 16, 'old_owners', 'new_owners', 'event_file'),
				('event_files', 'event_files_media_attachments_delete', 8, 'old_owners', NULL, 'event_file'),
				('event_videos', 'event_videos_media_attachments_insert', 4, NULL, 'new_owners', 'event_video'),
				('event_videos', 'event_videos_media_attachments_update', 16, 'old_owners', 'new_owners', 'event_video'),
				('event_videos', 'event_videos_media_attachments_delete', 8, 'old_owners', NULL, 'event_video')
			) expected(table_name, trigger_name, trigger_type, old_table, new_table, role)
			JOIN pg_trigger actual
			  ON actual.tgrelid = to_regclass('public.' || expected.table_name)
			 AND actual.tgname = expected.trigger_name
			 AND actual.tgtype = expected.trigger_type
			 AND actual.tgoldtable::TEXT IS NOT DISTINCT FROM expected.old_table
			 AND actual.tgnewtable::TEXT IS NOT DISTINCT FROM expected.new_table
			 AND actual.tgenabled = 'O'
			 AND NOT actual.tgisinternal
			 AND actual.tgfoid = to_regprocedure('public.sync_core_media_attachments()')
			 AND encode(actual.tgargs, 'hex') = encode(convert_to('event', 'UTF8'), 'hex') || '00'
				|| encode(convert_to(expected.role, 'UTF8'), 'hex') || '00'
				|| encode(convert_to('event_id', 'UTF8'), 'hex') || '00'
				|| encode(convert_to('media_id', 'UTF8'), 'hex') || '00'
		) = 6
		-- The functions are read by their source, not called: before the
		-- migration runs, media_roles_without_legacy does not exist.
		AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_roles_without_legacy'
			  AND prosrc LIKE '%(''core'', ''event_file'')%'
			  AND prosrc LIKE '%(''core'', ''event_video'')%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_role_purposes'
			  AND prosrc LIKE '%(''core'', ''event_file'', ''club_file'')%'
			  AND prosrc LIKE '%(''core'', ''event_video'', ''video'')%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_purpose_fits_role' AND prosrc LIKE '%media_roles_without_legacy()%'
		)`,
	// The ZIP check's result, archive_invalid, in both result checks. A
	// rerun of 20260928140000 puts back the checks without it; this
	// fingerprint then fails and the migration runs again.
	20260928180000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM (VALUES
				('media', 'media_scan_result_check', 'c', ` + "'" + `CHECK ((((scan_result IS NULL) OR (scan_result = ANY (ARRAY[''clean''::text, ''infected''::text, ''too_large_to_scan''::text, ''lost''::text, ''scan_timeout''::text, ''integrity''::text, ''archive_invalid''::text, ''archive_nested''::text]))) AND ((status = ''rejected''::text) = (COALESCE(scan_result, ''''::text) = ANY (ARRAY[''infected''::text, ''too_large_to_scan''::text, ''lost''::text, ''scan_timeout''::text, ''integrity''::text, ''archive_invalid''::text, ''archive_nested''::text]))) AND ((status <> ''scanning''::text) OR (scan_result IS NULL)) AND (scan_attempts >= 0)))` + "'" + `),
				('media_scan_rejections', 'media_scan_rejections_result_check', 'c', ` + "'" + `CHECK ((result = ANY (ARRAY[''infected''::text, ''too_large_to_scan''::text, ''lost''::text, ''scan_timeout''::text, ''integrity''::text, ''archive_invalid''::text, ''archive_nested''::text])))` + "'" + `)
			) expected(table_name, constraint_name, constraint_type, definition)
			JOIN pg_constraint actual
			  ON actual.conrelid = to_regclass('public.' || expected.table_name)
			 AND actual.conname = expected.constraint_name
			 AND actual.contype = expected.constraint_type::"char"
			 AND pg_get_constraintdef(actual.oid) = expected.definition
		) = 2`,
	// Video faststart: its state, backoff and claim columns, the check that
	// holds them, and the index the worker walks.
	20260929120000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM (VALUES
				('video_faststart', 'text', 'YES'),
				('video_faststart_attempts', 'int4', 'NO'),
				('video_faststart_retry_at', 'timestamptz', 'YES'),
				('video_faststart_claim_id', 'uuid', 'YES'),
				('video_faststart_claimed_until', 'timestamptz', 'YES')
			) expected(column_name, udt_name, is_nullable)
			JOIN information_schema.columns actual
			  ON actual.table_schema = 'public'
			 AND actual.table_name = 'media'
			 AND actual.column_name = expected.column_name
			 AND actual.udt_name = expected.udt_name
			 AND actual.is_nullable = expected.is_nullable
		) = 5
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.media')
			  AND conname = 'media_video_faststart_check'
			  AND contype = 'c'
			  AND pg_get_constraintdef(oid) = ` + "'" + `CHECK ((((video_faststart IS NULL) OR (video_faststart = ANY (ARRAY[''moved''::text, ''done''::text, ''not_needed''::text, ''failed''::text]))) AND (video_faststart_attempts >= 0) AND ((video_faststart_claim_id IS NULL) = (video_faststart_claimed_until IS NULL))))` + "'" + `
		)
		AND EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE schemaname = 'public' AND indexname = 'media_video_faststart_due_idx'
			  AND indexdef LIKE '%(id) WHERE ((purpose = ''video''::text) AND ((video_faststart IS NULL) OR (video_faststart = ''moved''::text)) AND (blob_purged_at IS NULL))'
		)`,
	// A video's poster: its column and foreign key, the index the purge and
	// the Team media library read, the statement triggers that write its
	// Media attachments (with the function that locks the Events before it
	// reads them and keeps a poster two videos share), and the role tables
	// that know its role. A rerun of
	// 20260928160000 puts back the role tables without it; this fingerprint
	// then fails and the migration runs again.
	20260929140000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'event_videos' AND column_name = 'poster_media_id'
			  AND udt_name = 'uuid' AND is_nullable = 'YES'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.event_videos')
			  AND conname = 'event_videos_poster_media_id_fkey'
			  AND contype = 'f'
			  AND pg_get_constraintdef(oid) = 'FOREIGN KEY (poster_media_id) REFERENCES media(id) ON DELETE SET NULL'
		)
		AND EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE schemaname = 'public' AND indexname = 'event_videos_poster_media_id_idx'
			  AND indexdef LIKE '%(poster_media_id) WHERE (poster_media_id IS NOT NULL)'
		)
		-- Statement triggers (tgtype: 4 insert, 16 update, 8 delete) that
		-- read the links through the transition tables the function names.
		AND (
			SELECT count(*) FROM (VALUES
				('event_videos_poster_attachments_insert', 4, NULL::TEXT, 'new_owners'),
				('event_videos_poster_attachments_update', 16, 'old_owners', 'new_owners'),
				('event_videos_poster_attachments_delete', 8, 'old_owners', NULL)
			) expected(trigger_name, trigger_type, old_table, new_table)
			JOIN pg_trigger actual
			  ON actual.tgrelid = to_regclass('public.event_videos')
			 AND actual.tgname = expected.trigger_name
			 AND actual.tgtype = expected.trigger_type
			 AND actual.tgoldtable::TEXT IS NOT DISTINCT FROM expected.old_table
			 AND actual.tgnewtable::TEXT IS NOT DISTINCT FROM expected.new_table
			 AND actual.tgenabled = 'O'
			 AND NOT actual.tgisinternal
			 AND actual.tgnargs = 0
			 AND actual.tgfoid = to_regprocedure('public.sync_event_video_poster_attachments()')
		) = 3
		-- The functions are read by their source, not called.
		AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'sync_event_video_poster_attachments'
			  AND prosrc LIKE '%''poster_media_id''%'
			  AND prosrc LIKE '%a.role = ''event_video_poster''%'
			  AND prosrc LIKE '%held.poster_media_id = gone.media_id%'
			  AND prosrc LIKE '%PERFORM 1 FROM events%ORDER BY id%FOR NO KEY UPDATE;%DELETE FROM media_attachments%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_role_purposes'
			  AND prosrc LIKE '%(''core'', ''event_video_poster'', ''event_cover'')%'
			  AND prosrc LIKE '%(''core'', ''event_video_poster'', ''event_gallery'')%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_roles_without_legacy'
			  AND prosrc LIKE '%(''core'', ''event_video_poster'')%'
		)`,
	// A video's frame: its column and foreign key, the worker's claim
	// columns and their check, the indexes the purge and the worker read,
	// the statement triggers that write its Media attachments (with the
	// function that locks the Events before it reads them), and the role
	// tables that know its role. A rerun of 20260929140000 puts back the role
	// tables without it; this fingerprint then fails and the migration runs
	// again.
	20260929160000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM (VALUES
				('frame_media_id', 'uuid', 'YES'),
				('frame_state', 'text', 'YES'),
				('frame_attempts', 'int4', 'NO'),
				('frame_retry_at', 'timestamptz', 'YES'),
				('frame_claim_id', 'uuid', 'YES'),
				('frame_claimed_until', 'timestamptz', 'YES')
			) expected(column_name, udt_name, is_nullable)
			JOIN information_schema.columns actual
			  ON actual.table_schema = 'public' AND actual.table_name = 'event_videos'
			 AND actual.column_name = expected.column_name
			 AND actual.udt_name = expected.udt_name
			 AND actual.is_nullable = expected.is_nullable
		) = 6
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.event_videos')
			  AND conname = 'event_videos_frame_media_id_fkey'
			  AND contype = 'f'
			  AND pg_get_constraintdef(oid) = 'FOREIGN KEY (frame_media_id) REFERENCES media(id) ON DELETE SET NULL'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.event_videos')
			  AND conname = 'event_videos_frame_check'
			  AND contype = 'c'
			  AND pg_get_constraintdef(oid) LIKE '%frame_state = ''failed''%'
			  AND pg_get_constraintdef(oid) LIKE '%frame_attempts >= 0%'
			  AND pg_get_constraintdef(oid) LIKE '%(frame_claim_id IS NULL) = (frame_claimed_until IS NULL)%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE schemaname = 'public' AND indexname = 'event_videos_frame_media_id_idx'
			  AND indexdef LIKE '%(frame_media_id) WHERE (frame_media_id IS NOT NULL)'
		)
		AND EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE schemaname = 'public' AND indexname = 'event_videos_frame_due_idx'
			  AND indexdef LIKE '%(event_id, media_id) WHERE ((frame_media_id IS NULL) AND (poster_media_id IS NULL) AND (frame_state IS NULL))'
		)
		-- Statement triggers (tgtype: 4 insert, 16 update, 8 delete) that
		-- read the links through the transition tables the function names.
		AND (
			SELECT count(*) FROM (VALUES
				('event_videos_frame_attachments_insert', 4, NULL::TEXT, 'new_owners'),
				('event_videos_frame_attachments_update', 16, 'old_owners', 'new_owners'),
				('event_videos_frame_attachments_delete', 8, 'old_owners', NULL)
			) expected(trigger_name, trigger_type, old_table, new_table)
			JOIN pg_trigger actual
			  ON actual.tgrelid = to_regclass('public.event_videos')
			 AND actual.tgname = expected.trigger_name
			 AND actual.tgtype = expected.trigger_type
			 AND actual.tgoldtable::TEXT IS NOT DISTINCT FROM expected.old_table
			 AND actual.tgnewtable::TEXT IS NOT DISTINCT FROM expected.new_table
			 AND actual.tgenabled = 'O'
			 AND NOT actual.tgisinternal
			 AND actual.tgnargs = 0
			 AND actual.tgfoid = to_regprocedure('public.sync_event_video_frame_attachments()')
		) = 3
		-- The functions are read by their source, not called.
		AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'sync_event_video_frame_attachments'
			  AND prosrc LIKE '%''frame_media_id''%'
			  AND prosrc LIKE '%a.role = ''event_video_frame''%'
			  AND prosrc LIKE '%held.frame_media_id = gone.media_id%'
			  AND prosrc LIKE '%PERFORM 1 FROM events%ORDER BY id%FOR NO KEY UPDATE;%DELETE FROM media_attachments%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_role_purposes'
			  AND prosrc LIKE '%(''core'', ''event_video_frame'', ''video_frame'')%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_roles_without_legacy'
			  AND prosrc LIKE '%(''core'', ''event_video_frame'')%'
		)`,
	// The address lookup: the key a Media is looked up by, an immutable
	// function read by its source (strpos, not LIKE, which would take the
	// pattern's backslashes for escapes), and the index built on it.
	20260929180000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM pg_proc
			WHERE oid = to_regprocedure('public.media_lookup_key(text)')
			  AND provolatile = 'i'
			  AND prorettype = 'text'::regtype
			  AND strpos(prosrc, $$regexp_replace(key, '^(videos/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.fs\.[0-9a-f]{32}\.mp4$', '\1.mp4')$$) > 0
		)
		AND EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE schemaname = 'public' AND indexname = 'media_lookup_key_idx'
			  AND indexdef = 'CREATE INDEX media_lookup_key_idx ON public.media USING btree (media_lookup_key(file_url))'
		)`,
	// The dashboard summary's index on an Event's Tickets by creation time.
	20261003120000: `
		SELECT 1 FROM pg_indexes
		WHERE schemaname = 'public' AND indexname = 'tickets_event_created_idx'
		  AND indexdef = 'CREATE INDEX tickets_event_created_idx ON public.tickets USING btree (event_id, created_at)'`,
	// The guest Answer file: a staged upload of no one, and the purpose in
	// Skyforms' answer role.
	20261004120000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'media_upload_staging' AND column_name = 'subject_id'
			  AND is_nullable = 'YES'
		)
		AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_role_purposes'
			  AND prosrc LIKE '%(''forms'', ''answer'', ''answer_file_guest'')%'
		)`,
	// Contact consents (ADR-0062): the table, its one-open-grant and audience
	// indexes, and its account reference guard.
	20261005100000: `
		SELECT 1
		WHERE to_regclass('public.contact_consents') IS NOT NULL
		AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'contact_consents' AND column_name = 'confirmation_mails'
		)
		AND to_regclass('public.contact_consents_open_user_idx') IS NOT NULL
		AND to_regclass('public.contact_consents_open_email_idx') IS NOT NULL
		AND to_regclass('public.contact_consents_audience_idx') IS NOT NULL
		AND EXISTS (
			SELECT 1 FROM pg_trigger
			WHERE tgrelid = to_regclass('public.contact_consents')
			  AND tgname = 'contact_consents_require_active_subject'
		)`,
	// The account erasure step that deletes a person's contact consents.
	20261005100100: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.account_deletion_steps')
		  AND conname = 'account_deletion_steps_step_check'
		  AND pg_get_constraintdef(oid) LIKE '%''erase_contact_consents''%'`,
	// The periodic destruction records (ADR-0062): the three tables and the
	// index that allows one open period.
	20261005120000: `
		SELECT 1
		WHERE to_regclass('public.retention_periods') IS NOT NULL
		AND to_regclass('public.retention_runs') IS NOT NULL
		AND to_regclass('public.retention_run_rules') IS NOT NULL
		AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'retention_periods' AND column_name = 'mode'
		)
		AND EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE schemaname = 'public' AND indexname = 'retention_periods_open_idx'
			  AND indexdef LIKE 'CREATE UNIQUE INDEX retention_periods_open_idx ON public.retention_periods %WHERE (closed_at IS NULL)'
		)`,
	// The retention sweep's click index: present, valid (a concurrent build
	// that stopped midway leaves an invalid one), partial, on url_hits(at).
	20261005140000: `
		SELECT 1 FROM pg_index i
		WHERE i.indexrelid = to_regclass('public.url_hits_personal_at_idx')
		  AND i.indrelid = to_regclass('public.url_hits')
		  AND i.indisvalid AND i.indpred IS NOT NULL
		  AND pg_get_indexdef(i.indexrelid) LIKE 'CREATE INDEX url_hits_personal_at_idx ON public.url_hits USING btree (at) WHERE %'`,
	// The certificate layout guard checks only the references a write
	// introduces: its function compares the row with the one it replaces.
	20261006120000: `
		SELECT 1 FROM pg_proc
		WHERE proname = 'require_current_certificate_layout_media'
		  AND prosrc LIKE '%old_manifest%'`,
	// url_hits_scrub v3's click index, as 20261005140000's: present, valid,
	// partial, on url_hits(at), and its predicate names utm_source.
	20261007120000: `
		SELECT 1 FROM pg_index i
		WHERE i.indexrelid = to_regclass('public.url_hits_personal_at_v3_idx')
		  AND i.indrelid = to_regclass('public.url_hits')
		  AND i.indisvalid AND i.indpred IS NOT NULL
		  AND pg_get_indexdef(i.indexrelid) LIKE 'CREATE INDEX url_hits_personal_at_v3_idx ON public.url_hits USING btree (at) WHERE %utm_source%'`,
	// v2's click index is gone.
	20261007120100: `SELECT 1 WHERE to_regclass('public.url_hits_personal_at_idx') IS NULL`,
	// SkyPass Google Wallet passes: the table, its one-active-pass index and
	// its account reference guard.
	20261008120000: `
		SELECT 1
		WHERE to_regclass('public.skypass_google_wallet_passes') IS NOT NULL
		AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'skypass_google_wallet_passes' AND column_name = 'last_counter'
		)
		AND to_regclass('public.skypass_google_wallet_passes_active_user_idx') IS NOT NULL
		AND EXISTS (
			SELECT 1 FROM pg_trigger
			WHERE tgrelid = to_regclass('public.skypass_google_wallet_passes')
			  AND tgname = 'skypass_google_wallet_passes_require_active_subject'
		)`,
	// The account erasure step that withdraws a person's Wallet passes.
	20261008120100: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.account_deletion_steps')
		  AND conname = 'account_deletion_steps_step_check'
		  AND pg_get_constraintdef(oid) LIKE '%''erase_skypass_wallet''%'`,
	// The team membership mail queue, its claim fence and its indexes.
	20261009120000: `
		SELECT 1
		WHERE to_regclass('public.team_membership_mails') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'team_membership_mails' AND column_name = 'claimed_at'
		  )
		  AND to_regclass('public.team_membership_mails_due_idx') IS NOT NULL
		  AND to_regclass('public.team_membership_mails_change_idx') IS NOT NULL
		  AND to_regclass('public.team_membership_mails_actor_idx') IS NOT NULL`,
	// The retired Team codes.
	20261012120000: `SELECT 1 WHERE to_regclass('public.retired_team_codes') IS NOT NULL`,
	// The Team audit record, its indexes and its finish-only trigger.
	20261012121000: `
		SELECT 1
		WHERE to_regclass('public.team_audit_records') IS NOT NULL
		  AND to_regclass('public.team_audit_records_group_idx') IS NOT NULL
		  AND to_regclass('public.team_audit_records_actor_idx') IS NOT NULL
		  AND to_regclass('public.team_audit_records_target_idx') IS NOT NULL
		  AND to_regclass('public.team_audit_records_occurred_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_trigger
			WHERE tgrelid = to_regclass('public.team_audit_records')
			  AND tgname = 'team_audit_records_finish_only'
		  )`,
	// The Event status (ADR 0066): its columns, its check, its index and the
	// guards of its two actor columns.
	20261012130000: `
		SELECT 1
		WHERE (
			SELECT count(*)
			FROM (VALUES
				('status'), ('published_at'), ('published_by'), ('cancelled_at'),
				('cancelled_by'), ('cancel_reason'), ('copied_from_event_id')
			) AS expected(column_name)
			JOIN information_schema.columns actual
			  ON actual.table_schema = 'public'
			 AND actual.table_name = 'events'
			 AND actual.column_name = expected.column_name
		) = 7
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.events')
			  AND conname = 'events_status_check'
			  AND pg_get_constraintdef(oid) LIKE '%draft%published%cancelled%'
		)
		AND to_regclass('public.events_current_status_idx') IS NOT NULL
		AND (
			SELECT count(*) FROM pg_trigger
			WHERE tgrelid = to_regclass('public.events')
			  AND tgname IN ('events_require_active_publisher', 'events_require_active_canceller')
			  AND NOT tgisinternal
		) = 2`,
	// Competitions, their Stages, Entrants and append-only ledger
	// (ADR-0068), with the ledger's triggers and its live-score index.
	20261012140000: `
		SELECT 1
		WHERE to_regclass('public.competitions') IS NOT NULL
		  AND to_regclass('public.competition_stages') IS NOT NULL
		  AND to_regclass('public.competition_entrants') IS NOT NULL
		  AND to_regclass('public.competition_entrant_members') IS NOT NULL
		  AND to_regclass('public.competition_submissions') IS NOT NULL
		  AND to_regclass('public.competition_adjustments') IS NOT NULL
		  AND to_regclass('public.competition_submissions_live_manual_idx') IS NOT NULL
		  AND (
			SELECT count(*) FROM pg_trigger
			WHERE NOT tgisinternal AND tgname IN (
				'competition_entrant_members_same_event',
				'competitions_event_is_fixed',
				'competition_submissions_append_only',
				'competition_adjustments_append_only',
				'competitions_require_active_creator',
				'competitions_require_active_archiver',
				'competition_entrants_require_active_creator',
				'competition_submissions_require_active_recorder',
				'competition_submissions_require_active_revoker',
				'competition_adjustments_require_active_recorder',
				'competition_adjustments_require_active_revoker'
			)
		  ) = 11`,
	// A denied row may carry no basis.
	20261012150000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.team_audit_records')
		  AND conname = 'team_audit_records_actor_basis_check'
		  AND pg_get_constraintdef(oid) LIKE '%''none''%'`,
	// Communication preferences: the table with its channel, its key (the
	// channel in it), its Group index and its guard against an erased
	// subject.
	20261012180000: `
		SELECT 1
		WHERE to_regclass('public.communication_preferences') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.communication_preferences')
			  AND conname = 'communication_preferences_channel_check'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.communication_preferences')
			  AND conname = 'communication_preferences_key'
			  AND pg_get_constraintdef(oid) LIKE '%(user_id, channel, scope, group_id, news_kind)%'
		  )
		  AND to_regclass('public.communication_preferences_group_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_trigger
			WHERE tgrelid = to_regclass('public.communication_preferences')
			  AND tgname = 'communication_preferences_require_active_subject'
		  )`,
	// The account erasure step that deletes a person's announcement
	// preferences.
	20261012180100: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.account_deletion_steps')
		  AND conname = 'account_deletion_steps_step_check'
		  AND pg_get_constraintdef(oid) LIKE '%''erase_communication_preferences''%'`,
	// The privilege notice queue and its indexes.
	20261012190000: `
		SELECT 1
		WHERE to_regclass('public.privilege_notice_mails') IS NOT NULL
		  AND to_regclass('public.privilege_notice_mails_due_idx') IS NOT NULL
		  AND to_regclass('public.privilege_notice_mails_change_idx') IS NOT NULL
		  AND to_regclass('public.privilege_notice_mails_recipient_idx') IS NOT NULL
		  AND to_regclass('public.privilege_notice_mails_person_idx') IS NOT NULL
		  AND to_regclass('public.privilege_notice_mails_subject_idx') IS NOT NULL
		  AND to_regclass('public.privilege_notice_mails_actor_idx') IS NOT NULL`,
	// The tracking preference: the category CHECK takes scope 'tracking',
	// the withdrawal outbox and the audit trail with their indexes.
	20261019120000: `
		SELECT 1
		WHERE to_regclass('public.communication_tracking_withdrawals') IS NOT NULL
		  AND to_regclass('public.communication_tracking_withdrawals_due_idx') IS NOT NULL
		  AND to_regclass('public.communication_tracking_changes') IS NOT NULL
		  AND to_regclass('public.communication_tracking_changes_user_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.communication_preferences')
			  AND conname = 'communication_preferences_category_check'
			  AND pg_get_constraintdef(oid) LIKE '%''tracking''%'
		  )`,
	// Registration closure (ADR 0066 addendum, ticket 12): the three
	// columns.
	20261020120000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'events'
			  AND column_name IN ('registration_closed', 'registration_closes_at', 'registration_closed_at')
		) = 3`,
	// The Competitions an Event's cancellation cancelled (ADR 0066
	// addendum, ticket 04): the two columns and their check.
	20261020130000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'competitions'
			  AND column_name IN ('cancelled_with_event_at', 'status_before_event_cancel')
		) = 2
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.competitions')
			  AND conname = 'competitions_status_before_event_cancel_check'
		)`,
	// The Event status mails (ticket 14): the queue, its record of sends,
	// their indexes and the cancellation's mark.
	20261020140000: `
		SELECT 1
		WHERE to_regclass('public.event_status_mails') IS NOT NULL
		  AND to_regclass('public.event_status_mail_sends') IS NOT NULL
		  AND to_regclass('public.event_status_mails_due_idx') IS NOT NULL
		  AND to_regclass('public.event_status_mails_event_idx') IS NOT NULL
		  AND to_regclass('public.event_status_mail_sends_ticket_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'events' AND column_name = 'cancel_notified_at'
		  )`,
	// The Welcome mail's mark on users (docs/user-sync.md).
	20261020180000: `SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'users' AND column_name = 'welcome_sent_at'`,
	// The Event's feedback form (etkinlik geri bildirim formu, ticket 02):
	// the four columns and the mode's check.
	20261020190000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'events'
			  AND column_name IN ('feedback_mode', 'feedback_form_url', 'feedback_form_alias', 'feedback_auto_send')
		) = 4
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.events') AND conname = 'events_feedback_mode_check'
		  )`,
	// A Session's feedback form (etkinlik geri bildirim formu, ticket 03):
	// the three columns.
	20261020190100: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'sessions'
			  AND column_name IN ('feedback_form_url', 'feedback_form_alias', 'feedback_auto_send')
		) = 3`,
	// Feedback invites (etkinlik geri bildirim formu, ticket 04): the two
	// tables, their indexes and the counting trigger.
	20261020190200: `
		SELECT 1
		WHERE to_regclass('public.feedback_invites') IS NOT NULL
		  AND to_regclass('public.feedback_invite_counts') IS NOT NULL
		  AND to_regclass('public.feedback_invites_form_idx') IS NOT NULL
		  AND to_regclass('public.feedback_invites_sent_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_trigger
			WHERE tgrelid = to_regclass('public.feedback_invites') AND tgname = 'feedback_invites_count'
		  )`,
	// Feedback mail (etkinlik geri bildirim formu, ticket 06): the three
	// tables and the queue's indexes.
	20261025180000: `
		SELECT 1
		WHERE to_regclass('public.feedback_mail_targets') IS NOT NULL
		  AND to_regclass('public.feedback_mails') IS NOT NULL
		  AND to_regclass('public.feedback_mail_items') IS NOT NULL
		  AND to_regclass('public.feedback_mails_due_idx') IS NOT NULL
		  AND to_regclass('public.feedback_mails_ticket_idx') IS NOT NULL`,
	// Feedback reminder (ticket 07): the reminder kind, the two columns
	// (sent, reminder_planned_at), the closings table and the two indexes.
	20261025180100: `
		SELECT 1
		WHERE to_regclass('public.feedback_form_closings') IS NOT NULL
		  AND to_regclass('public.feedback_mails_remind_idx') IS NOT NULL
		  AND to_regclass('public.feedback_invites_event_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'feedback_mails' AND column_name = 'reminder_planned_at'
		  )
		  AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'feedback_mails' AND column_name = 'sent'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.feedback_mails') AND conname = 'feedback_mails_kind_check'
			  AND pg_get_constraintdef(oid) LIKE '%reminder%'
		  )`,
	// KVKK md. 11 data subject requests (docs/subject-requests.md): the
	// register, its audit trail and their indexes.
	20261027120000: `
		SELECT 1
		WHERE to_regclass('public.subject_requests') IS NOT NULL
		  AND to_regclass('public.subject_request_events') IS NOT NULL
		  AND to_regclass('public.subject_requests_open_idx') IS NOT NULL
		  AND to_regclass('public.subject_requests_answered_idx') IS NOT NULL
		  AND to_regclass('public.subject_request_events_request_idx') IS NOT NULL`,
	// Management membership terms (grup-yonetimi 11): the terms, their
	// mails and the job's runs, with the indexes.
	20261027140000: `
		SELECT 1
		WHERE to_regclass('public.management_membership_terms') IS NOT NULL
		  AND to_regclass('public.management_membership_terms_open_idx') IS NOT NULL
		  AND to_regclass('public.management_membership_terms_ends_idx') IS NOT NULL
		  AND to_regclass('public.management_membership_terms_granted_idx') IS NOT NULL
		  AND to_regclass('public.management_term_mails') IS NOT NULL
		  AND to_regclass('public.management_term_mails_due_idx') IS NOT NULL
		  AND to_regclass('public.management_term_mails_recipient_idx') IS NOT NULL
		  AND to_regclass('public.management_term_mails_subject_idx') IS NOT NULL
		  AND to_regclass('public.management_term_runs') IS NOT NULL
		  AND to_regclass('public.management_term_runs_started_idx') IS NOT NULL`,
	// The Team audit record takes the term actions and the system basis.
	20261027140100: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_action_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%membership.term.expired%'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_actor_basis_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%system%'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_target_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%membership.term.extend%'
		  )`,
	// The claim holding a certificate job (horizontal-scale ticket 25).
	20261027150000: `SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'certificate_jobs' AND column_name = 'lease_token'`,
	// The Group of a queued membership mail by its id (ADR 0065 ticket 07).
	20261027190000: `SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'team_membership_mails' AND column_name = 'group_id'`,
	// The team page notice's ledger (docs/team-page-consent.md,
	// ekip-yetki-devri 21).
	20261030100000: `SELECT 1 WHERE to_regclass('public.team_page_notices') IS NOT NULL`,
	// One retired code whatever its case (docs/team-codes.md,
	// ekip-yetki-devri 15): the unique lower(code) index and the table of
	// the rows it moved aside.
	20261030110000: `
		SELECT 1
		WHERE to_regclass('public.retired_team_codes_case_duplicates') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_index
			WHERE indexrelid = to_regclass('public.retired_team_codes_lower_code_idx')
			  AND indisunique AND indisvalid
		  )`,
	// The basis a competition ledger row's writer and revoker wrote on
	// (docs/competitions.md "Who", yarışma modülü ticket 25), and the
	// append-only rule that lets revoked_basis be written with the
	// revocation.
	20261031120000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'competition_submissions' AND column_name = 'revoked_basis'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE oid = to_regprocedure('public.competition_ledger_append_only()')
			  AND prosrc LIKE '%revoked_basis%'
		  )`,
	// When each account deletion notice was taken in hand
	// (docs/account-lifecycle.md, "Deletion notices").
	20261031230000: `SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'account_deletion_requests' AND column_name = 'completed_notice_at'`,
	// events.active dropped (ADR 0066: active is derived).
	20261106120000: `
		SELECT 1
		WHERE to_regclass('public.events') IS NOT NULL
		  AND NOT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'events' AND column_name = 'active'
		  )`,
	// App preferences (ADR 0081): the table with its size CHECK and its
	// guard against an erased subject.
	20261108120000: `
		SELECT 1
		WHERE to_regclass('public.app_preferences') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.app_preferences')
			  AND conname = 'app_preferences_value_bytes_check'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_trigger
			WHERE tgrelid = to_regclass('public.app_preferences')
			  AND tgname = 'app_preferences_require_active_subject'
		  )`,
	// The account erasure step that deletes a person's app preferences.
	20261108120100: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.account_deletion_steps')
		  AND conname = 'account_deletion_steps_step_check'
		  AND pg_get_constraintdef(oid) LIKE '%''erase_app_preferences''%'`,
	// The Event change Notification queue (event.updated), its record of
	// sends and their indexes.
	20261108160000: `
		SELECT 1
		WHERE to_regclass('public.event_update_notifications') IS NOT NULL
		  AND to_regclass('public.event_update_notification_sends') IS NOT NULL
		  AND to_regclass('public.event_update_notifications_gathering_idx') IS NOT NULL
		  AND to_regclass('public.event_update_notifications_due_idx') IS NOT NULL
		  AND to_regclass('public.event_update_notifications_event_idx') IS NOT NULL
		  AND to_regclass('public.event_update_notification_sends_ticket_idx') IS NOT NULL`,
	// A Ticket's access key, code and QR version
	// (docs/ticket-access-key-and-code.md): the three columns, their two
	// unique indexes and the defaults' function.
	20261122120000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'tickets'
			  AND column_name IN ('access_key', 'code', 'qr_version')
		  ) = 3
		  AND to_regclass('public.tickets_access_key_idx') IS NOT NULL
		  AND to_regclass('public.tickets_code_idx') IS NOT NULL
		  AND to_regprocedure('public.ticket_random_text(text, integer)') IS NOT NULL`,
	// Sending a Ticket's mail again (docs/ticket-resend.md): the queue's
	// resend column, the record of resends and its two indexes.
	20261122130000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'ticket_notifications' AND column_name = 'resend'
		  )
		  AND to_regclass('public.ticket_resends') IS NOT NULL
		  AND to_regclass('public.ticket_resends_request_idx') IS NOT NULL
		  AND to_regclass('public.ticket_resends_recent_idx') IS NOT NULL`,
	// The Team audit record's ticket actions (docs/ticket-resend.md).
	20261122140000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_action_check'
		  AND convalidated AND pg_get_constraintdef(oid) LIKE '%ticket.link.renew%'`,
	// An Event's point and address (docs/event-location.md): the three
	// columns and their check.
	20261122150000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM (VALUES
				('location_lat', 'float8', 'YES'),
				('location_lng', 'float8', 'YES'),
				('location_address', 'text', 'NO')
			) expected(column_name, udt_name, is_nullable)
			JOIN information_schema.columns actual
			  ON actual.table_schema = 'public' AND actual.table_name = 'events'
			 AND actual.column_name = expected.column_name
			 AND actual.udt_name = expected.udt_name
			 AND actual.is_nullable = expected.is_nullable
		) = 3
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.events')
			  AND conname = 'events_location_point_check'
			  AND contype = 'c'
			  AND pg_get_constraintdef(oid) LIKE '%(location_lat IS NULL) = (location_lng IS NULL)%'
			  AND pg_get_constraintdef(oid) LIKE '%char_length(location_address) <= 300%'
		)`,
	// An Event's map image (docs/event-map.md): its columns and their
	// check, the indexes the purge and the worker read, the statement
	// triggers that write its Media attachments, and the role tables that
	// know its role. A rerun of 20261004120000 puts back the role tables
	// without it; this fingerprint then fails and the migration runs again.
	20261122160000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM (VALUES
				('map_media_id', 'uuid', 'YES'),
				('map_state', 'text', 'YES'),
				('map_attempts', 'int4', 'NO'),
				('map_retry_at', 'timestamptz', 'YES'),
				('map_claim_id', 'uuid', 'YES'),
				('map_claimed_until', 'timestamptz', 'YES')
			) expected(column_name, udt_name, is_nullable)
			JOIN information_schema.columns actual
			  ON actual.table_schema = 'public' AND actual.table_name = 'events'
			 AND actual.column_name = expected.column_name
			 AND actual.udt_name = expected.udt_name
			 AND actual.is_nullable = expected.is_nullable
		) = 6
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.events')
			  AND conname = 'events_map_media_id_fkey'
			  AND contype = 'f'
			  AND pg_get_constraintdef(oid) = 'FOREIGN KEY (map_media_id) REFERENCES media(id) ON DELETE SET NULL'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.events')
			  AND conname = 'events_map_check'
			  AND contype = 'c'
			  AND pg_get_constraintdef(oid) LIKE '%(map_claim_id IS NULL) = (map_claimed_until IS NULL)%'
		)
		AND to_regclass('public.events_map_media_id_idx') IS NOT NULL
		AND to_regclass('public.events_map_due_idx') IS NOT NULL
		AND (
			SELECT count(*) FROM (VALUES
				('events_map_attachments_insert', 4),
				('events_map_attachments_update', 16),
				('events_map_attachments_delete', 8)
			) expected(trigger_name, trigger_type)
			JOIN pg_trigger actual
			  ON actual.tgrelid = to_regclass('public.events')
			 AND actual.tgname = expected.trigger_name
			 AND actual.tgtype = expected.trigger_type
			 AND actual.tgenabled = 'O'
			 AND NOT actual.tgisinternal
			 AND actual.tgfoid = to_regprocedure('public.sync_core_media_attachments()')
			 AND strpos(encode(actual.tgargs, 'escape'), 'event_map') > 0
		) = 3
		AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_role_purposes'
			  AND prosrc LIKE '%(''core'', ''event_map'', ''event_map'')%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_roles_without_legacy'
			  AND prosrc LIKE '%(''core'', ''event_map'')%'
		)`,
	// An Event's ticket image (docs/ticket-image.md): its table with the
	// check, the index the purge reads, the statement triggers that write
	// its Media attachments, and the role tables that know its role. (Kept
	// beside the map's, the ticket's other picture.)
	20261127190000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.event_ticket_images')
			  AND conname = 'event_ticket_images_check'
			  AND contype = 'c'
			  AND pg_get_constraintdef(oid) LIKE '%crop_y + crop_h%'
		)
		AND to_regclass('public.event_ticket_images_media_id_idx') IS NOT NULL
		AND (
			SELECT count(*) FROM (VALUES
				('event_ticket_images_attachments_insert', 4),
				('event_ticket_images_attachments_update', 16),
				('event_ticket_images_attachments_delete', 8)
			) expected(trigger_name, trigger_type)
			JOIN pg_trigger actual
			  ON actual.tgrelid = to_regclass('public.event_ticket_images')
			 AND actual.tgname = expected.trigger_name
			 AND actual.tgtype = expected.trigger_type
			 AND actual.tgenabled = 'O'
			 AND NOT actual.tgisinternal
			 AND actual.tgfoid = to_regprocedure('public.sync_core_media_attachments()')
			 AND strpos(encode(actual.tgargs, 'escape'), 'event_ticket_image') > 0
		) = 3
		AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_role_purposes'
			  AND prosrc LIKE '%(''core'', ''event_ticket_image'', ''event_cover'')%'
			  AND prosrc LIKE '%(''core'', ''event_ticket_image'', ''event_gallery'')%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_roles_without_legacy'
			  AND prosrc LIKE '%(''core'', ''event_ticket_image'')%'
		)`,
	// The map regions (docs/event-map.md): the table with its check and its
	// two indexes.
	20261122170000: `
		SELECT 1
		WHERE to_regclass('public.map_regions') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.map_regions') AND conname = 'map_regions_check'
			  AND pg_get_constraintdef(oid) LIKE '%(claim_id IS NULL) = (claimed_until IS NULL)%'
		  )
		  AND to_regclass('public.map_regions_live_box_idx') IS NOT NULL
		  AND to_regclass('public.map_regions_status_idx') IS NOT NULL`,
	// The Team audit record's account actions (docs/user-accounts.md): the
	// wider action check and the person's account index.
	20261122190000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_action_check'
		  AND convalidated AND pg_get_constraintdef(oid) LIKE '%user.lockout.clear%'
		  AND to_regclass('public.team_audit_records_user_idx') IS NOT NULL`,
	// The Team audit record takes user.delete and user.logout.
	20261231100000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_action_check'
		  AND pg_get_constraintdef(oid) LIKE '%''user.delete''%''user.logout''%'`,
	// The check 20261231100000 widened NOT VALID, validated.
	20261231100100: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_action_check'
		  AND convalidated AND pg_get_constraintdef(oid) LIKE '%''user.delete''%''user.logout''%'`,
	// The Team audit record's way (docs/team-audit.md): the via column, its
	// check and the finish-only trigger that keeps it.
	20261123200000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_via_check'
		  AND convalidated AND pg_get_constraintdef(oid) LIKE '%access_review%'
		  AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'team_audit_records' AND column_name = 'via'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'team_audit_records_finish_only' AND prosrc LIKE '%NEW.via IS DISTINCT FROM OLD.via%'
		  )`,
	// The certificate rule's threshold and Session marks
	// (docs/certificate-rule.md): each column's check, which names it.
	20261123230000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.sessions') AND conname = 'sessions_required_is_counted' AND convalidated
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.events') AND conname = 'events_attendance_min_count_check' AND convalidated
		  )`,
	// A manual issue's justification (docs/certificate-rule.md): the
	// column's check, which names it.
	20261124000000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.certificate_batches')
		  AND conname = 'certificate_batches_justification_check' AND convalidated`,
	// Automatic attendance finalization (docs/certificate-rule.md): the
	// Event's switch, the finalization's source check and the batch reason
	// check that takes 'rescan'.
	20261124010000: `
		SELECT 1 FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'events' AND column_name = 'attendance_auto_finalize'
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.certificate_event_state')
			  AND conname = 'certificate_event_state_finalized_source_check' AND convalidated
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.certificate_batches') AND conname = 'certificate_batches_reason_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%rescan%'
		  )`,
	// "Sertifikaları otomatik gönder" (docs/certificate-rule.md): the
	// Event's switch is off by default.
	20261127201000: `
		SELECT 1 FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'events' AND column_name = 'attendance_auto_finalize'
		  AND column_default = 'false'`,
	// A certificate's attendance snapshot (docs/certificate-rule.md): the
	// three columns' check, which names them.
	20261124020000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.certificates')
		  AND conname = 'certificates_attendance_snapshot_check' AND convalidated`,
	// A Ticket's status (docs/ticket-cancellation.md): the six columns,
	// the status and cancellation checks, the Event's status index, the
	// audit actions ticket.cancel and ticket.restore and the basis
	// event_editor.
	20261124100000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'tickets'
			  AND column_name IN ('status', 'status_changed_at', 'waitlisted_at', 'cancelled_at', 'cancelled_by', 'cancel_reason')
		) = 6
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.tickets') AND conname = 'tickets_status_check' AND convalidated
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.tickets') AND conname = 'tickets_cancelled_check' AND convalidated
		)
		AND to_regclass('public.tickets_event_status_idx') IS NOT NULL
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_action_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%ticket.restore%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_actor_basis_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%event_editor%'
		)`,
	// An Event's capacity and waiting list (docs/event-capacity.md): the
	// waiting list's switch, the queued mail's kind and its check, the
	// waiting list's index, the audit action ticket.promote with the basis
	// event_editor.
	20261124110000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'events' AND column_name = 'waitlist_enabled'
		)
		AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'ticket_notifications' AND column_name = 'kind'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.ticket_notifications') AND conname = 'ticket_notifications_kind_check' AND convalidated
		)
		AND to_regclass('public.tickets_waitlist_idx') IS NOT NULL
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_action_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%ticket.promote%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_actor_basis_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%ticket.promote%'
		)`,
	// A Ticket's cancellation mail and the forms answer it came from
	// (docs/ticket-status-mail.md, docs/form-response-tickets.md): the
	// queued mail's kind check that takes cancelled, the Ticket's answer
	// and its index.
	20261124130000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.ticket_notifications') AND conname = 'ticket_notifications_kind_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%cancelled%'
		)
		AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'tickets' AND column_name = 'form_response_id'
		)
		AND to_regclass('public.tickets_form_response_idx') IS NOT NULL`,
	// The reminder the day before an Event (docs/event-reminder.md): its two
	// tables and the queue's three indexes.
	20261124140000: `
		SELECT 1
		WHERE to_regclass('public.event_reminders') IS NOT NULL
		  AND to_regclass('public.event_reminder_mails') IS NOT NULL
		  AND to_regclass('public.event_reminder_mails_due_idx') IS NOT NULL
		  AND to_regclass('public.event_reminder_mails_event_idx') IS NOT NULL
		  AND to_regclass('public.event_reminder_mails_attempted_idx') IS NOT NULL`,
	// The door's mode and Venue entry (docs/venue-entry.md): the Event's
	// entry_mode with its check, the venue_entries table with its one entry
	// a day, its source check, its two indexes and its writer's guard.
	20261124150000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'events' AND column_name = 'entry_mode'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.events') AND conname = 'events_entry_mode_check' AND convalidated
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.venue_entries') AND conname = 'venue_entries_ticket_day_key' AND contype = 'u'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.venue_entries') AND conname = 'venue_entries_source_check' AND convalidated
		)
		AND to_regclass('public.venue_entries_event_day_idx') IS NOT NULL
		AND to_regclass('public.venue_entries_check_in_idx') IS NOT NULL
		AND EXISTS (
			SELECT 1 FROM pg_trigger
			WHERE tgrelid = to_regclass('public.venue_entries') AND tgname = 'venue_entries_require_active_writer' AND NOT tgisinternal
		)`,
	// core.forms' version order (docs/integration-events.md "core.forms").
	20261124160000: `SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'forms_record_versions'`,
	// Pulling forms' answers (docs/form-pulls.md): the jobs and the
	// watermarks.
	20261124161000: `
		SELECT 1
		WHERE to_regclass('public.form_pulls') IS NOT NULL
		  AND to_regclass('public.form_pulls_form_kind_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'form_pull_watermarks' AND column_name = 'last_backfill_at'
		  )`,
	// The certificate mail queue (docs/certificate-mail.md): the table and
	// its two unique indexes.
	20261125101500: `
		SELECT 1
		WHERE to_regclass('public.certificate_mails') IS NOT NULL
		  AND to_regclass('public.certificate_mails_issued_key') IS NOT NULL
		  AND to_regclass('public.certificate_mails_pending_key') IS NOT NULL
		  AND to_regclass('public.certificate_mail_resend_all') IS NOT NULL
		  AND (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'certificate_mails'
			  AND column_name IN ('first_tried_at', 'resend_scope')
		  ) = 2`,
	// An Event's external registration link and the attendee import
	// (docs/attendee-import.md): the column, its check, and the audit
	// action ticket.import with the basis event_editor.
	20261125201700: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'events' AND column_name = 'external_registration_url'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.events') AND conname = 'events_external_registration_url_check' AND convalidated
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_action_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%ticket.import.preview%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_actor_basis_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%ticket.import.preview%'
		)`,
	// The door's mails (docs/attendance-mail.md): the Event's two switches
	// and its attendee note with its check,
	// the queue's kind check and its two one-a-day/one-a-Session keys.
	20261125203000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'events'
			  AND column_name IN ('attendance_welcome_mail', 'attendance_recorded_mail', 'attendee_note')
		) = 3
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.events') AND conname = 'events_attendee_note_check' AND convalidated
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.attendance_mails') AND conname = 'attendance_mails_kind_check' AND convalidated
		)
		AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'attendance_mails' AND column_name = 'mail_key'
		)
		AND to_regclass('public.attendance_mails_welcome_key') IS NOT NULL
		AND to_regclass('public.attendance_mails_recorded_key') IS NOT NULL
		AND to_regclass('public.attendance_mails_due_idx') IS NOT NULL
		AND to_regclass('public.attendance_mails_done_idx') IS NOT NULL`,
	// An Event's ticket note with its check (docs/ticket-note.md); rolling
	// back keeps both, so the fingerprint still finds them after a down.
	20261127210000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.events') AND conname = 'events_ticket_note_check' AND convalidated`,
	// An attendee export in the Team audit record (docs/attendee-export.md):
	// the action check takes ticket.export, and the event editor's basis
	// with it. Rolling back keeps the action check wide.
	20261127223000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_action_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%ticket.export%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_actor_basis_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%ticket.export%'
		)`,
	// An Event's raffles (docs/raffle.md): their two tables, and the Team
	// audit checks taking raffle.draw and raffle.forfeit (as an event
	// editor's too). Rolling back keeps all of them.
	20261127233000: `
		SELECT 1
		WHERE to_regclass('public.event_raffles') IS NOT NULL
		  AND to_regclass('public.event_raffle_entries') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_action_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%raffle.forfeit%'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_actor_basis_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%raffle.forfeit%'
		  )`,
	// SkyNotify's names (ADR 0091): the step CHECK takes erase_skynotify and
	// not erase_skymail. The file renames the rows in the same transaction.
	// After a rollback (db/tasima/skynotify-geri.sql) the CHECK names
	// erase_skymail again, so the newer image runs the file once more. Rows
	// are not looked at: an older replica still running for a moment may
	// write an old error code, which must not stop the newer one's start.
	20261125210000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.account_deletion_steps')
		  AND conname = 'account_deletion_steps_step_check'
		  AND pg_get_constraintdef(oid) LIKE '%''erase_skynotify''%'
		  AND pg_get_constraintdef(oid) NOT LIKE '%''erase_skymail''%'`,
	// The management term job's removal (docs/management-membership-terms.md):
	// the system basis takes member.remove, and the runs' two columns with
	// the removal's check.
	20261126101700: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_actor_basis_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%membership.term.expired%member.remove%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.management_term_runs') AND conname = 'management_term_runs_removal_check' AND convalidated
		)
		AND (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'management_term_runs' AND column_name IN ('removal', 'removed')
		) = 2`,
	// The offline door's scan moment (docs/offline-door.md): the column on
	// both door tables.
	20261126102700: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND column_name = 'scanned_at'
			  AND table_name IN ('ticket_checkins', 'venue_entries')
		) = 2`,
	// Keycloak console changes in the Team audit record
	// (docs/console-audit.md): the event id column and its unique index,
	// the console via and basis, the reader's cursor and the notice marker.
	20261126110000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'team_audit_records' AND column_name = 'keycloak_event_id'
		)
		AND to_regclass('public.team_audit_records_keycloak_event_idx') IS NOT NULL
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_actor_basis_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%console%'
			  AND pg_get_constraintdef(oid) LIKE '%member.remove%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_action_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%keycloak.role%'
		)
		AND to_regclass('public.console_audit_cursor') IS NOT NULL
		AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'privilege_notice_mails' AND column_name = 'via'
		)`,
	// The editor's choice about telling an Event's Ticket holders
	// (docs/event-updated-notification.md#the-editors-choice): the told
	// fields of a waiting notice and the record of the answers with its
	// two indexes.
	20261126140000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'event_update_notifications' AND column_name = 'told_fields'
		)
		AND to_regclass('public.event_change_notice_choices') IS NOT NULL
		AND to_regclass('public.event_change_notice_choices_event_idx') IS NOT NULL
		AND to_regclass('public.event_change_notice_choices_decided_by_idx') IS NOT NULL`,
	// The door staff mail's queue (docs/door-staff-mail.md) and its two
	// indexes.
	20261126150000: `
		SELECT 1
		WHERE to_regclass('public.door_staff_notifications') IS NOT NULL
		  AND to_regclass('public.door_staff_notifications_due_idx') IS NOT NULL
		  AND to_regclass('public.door_staff_notifications_user_idx') IS NOT NULL`,
	// An Event's Co-organizers (docs/co-organizers.md): the table with its
	// choices' check, its two indexes and the guards of its two account
	// links.
	20261126151000: `
		SELECT 1
		WHERE to_regclass('public.event_co_organizers') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.event_co_organizers')
			  AND conname = 'event_co_organizers_choices_check' AND convalidated
		  )
		  AND to_regclass('public.event_co_organizers_user_idx') IS NOT NULL
		  AND to_regclass('public.event_co_organizers_team_idx') IS NOT NULL
		  AND (
			SELECT count(*) FROM pg_trigger
			WHERE tgrelid = to_regclass('public.event_co_organizers')
			  AND tgname IN ('event_co_organizers_require_active_subject', 'event_co_organizers_require_active_adder')
			  AND tgfoid = to_regprocedure('public.require_active_account_reference()')
			  AND NOT tgisinternal
		  ) = 2`,
	// The digests of the details a waiting notice tells
	// (docs/event-updated-notification.md#other-details).
	20261126160000: `
		SELECT 1 FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'event_update_notifications' AND column_name = 'before_details'`,
	// Event templates (docs/certificate-event-templates.md): the column
	// with its key to events, and the partial unique index of one current
	// Event template per Event.
	20261126173000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'certificate_templates' AND column_name = 'event_id'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.certificate_templates') AND contype = 'f'
			  AND confrelid = to_regclass('public.events') AND confdeltype = 'r'
		)
		AND EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE schemaname = 'public' AND tablename = 'certificate_templates'
			  AND indexname = 'certificate_templates_one_per_event'
			  AND indexdef LIKE 'CREATE UNIQUE INDEX%(event_id)%archived_at IS NULL%'
		)`,
	// The record of legacy Answer files moved into private storage
	// (docs/media-lifecycle.md, "Legacy Answer files").
	20261126180000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'media_legacy_answer_moves'
			  AND column_name IN ('media_id', 'public_key', 'moved_at', 'public_deleted_at')
		) = 4
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.media_legacy_answer_moves') AND conname = 'media_legacy_answer_moves_order_check'
		)`,
	// A converted PDF background's original is one of the Media a layout
	// links (docs/certificate-template-errors.md, "Background text
	// conversion").
	20261127131500: `
		SELECT 1 FROM pg_proc
		WHERE proname = 'certificate_layout_media_ids' AND prosrc LIKE '%backgroundOriginalMediaId%'`,
	// Certificate fonts (docs/certificate-fonts.md): the table with its
	// unique face index, a layout's Media ids that count fontMediaId, and
	// the font's role in the role table.
	20261127183000: `
		SELECT 1
		WHERE to_regclass('public.certificate_fonts') IS NOT NULL
		  AND to_regclass('public.certificate_fonts_unique_face') IS NOT NULL
		  AND EXISTS (SELECT 1 FROM pg_proc WHERE proname = 'certificate_layout_media_ids' AND prosrc LIKE '%fontMediaId%')
		  AND EXISTS (SELECT 1 FROM media_role_purposes() WHERE role = 'certificate_font')`,
	// Form mappings (docs/form-mappings.md): the table with its two checks
	// and the form index.
	20261127100000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'event_form_mappings'
			  AND column_name IN ('event_id', 'form_id', 'first_name_question', 'last_name_question', 'full_name_question', 'email_question', 'updated_by', 'updated_at')
		) = 8
		AND (
			SELECT count(*) FROM pg_constraint
			WHERE conrelid = to_regclass('public.event_form_mappings')
			  AND conname IN ('event_form_mappings_names_check', 'event_form_mappings_ids_check')
		) = 2
		AND to_regclass('public.event_form_mappings_form_idx') IS NOT NULL`,
	// Guest account links (docs/guest-account-links.md): the mark's two
	// checks, which name its columns, and the switch's table (read by name:
	// before the migration it does not exist). Rolling back keeps all of
	// them (it takes the links back, not the schema).
	20261127234500: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM pg_constraint
			WHERE conname IN ('tickets_owner_link_check', 'certificates_owner_link_check')
			  AND conrelid IN (to_regclass('public.tickets'), to_regclass('public.certificates'))
		) = 2
		AND to_regclass('public.guest_account_link_settings') IS NOT NULL`,
	// Forms' decline of a Ticket's answer kept as a mark, with the
	// answer's form and status (K6, docs/form-response-tickets.md).
	20261127110000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'tickets'
			  AND column_name IN ('forms_rejected_at', 'form_response_form_id', 'form_response_status')
		) = 3
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.tickets') AND conname = 'tickets_form_response_status_check'
		)`,
	// An Event's theme and ticket colour (docs/event-theme.md): both
	// columns and both checks (NOT VALID: not convalidated).
	20261127200000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'events'
			  AND column_name IN ('theme', 'ticket_accent_color')
		) = 2
		AND (
			SELECT count(*) FROM pg_constraint
			WHERE conrelid = to_regclass('public.events')
			  AND conname IN ('events_theme_check', 'events_ticket_accent_color_check')
		) = 2`,
	// Unticketed respondents (docs/form-respondents.md): the two tables, the
	// Event's setting and form_pulls' collect kind, with no collect job parked
	// by a rollback (the up migration runs again and puts it back).
	20261127170000: `
		SELECT 1
		WHERE to_regclass('public.event_form_respondents_response_idx') IS NOT NULL
		AND to_regclass('public.respondent_ticket_jobs_open_idx') IS NOT NULL
		AND to_regclass('public.event_form_collect_counts') IS NOT NULL
		AND EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'event_form_respondents_require_active_subject')
		AND (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'events' AND column_name = 'form_responses_auto_ticket'
		) = 1
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.form_pulls') AND conname = 'form_pulls_kind_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%collect%')
		AND NOT EXISTS (SELECT 1 FROM form_pulls WHERE kind = 'collect' AND next_attempt_at = 'infinity')`,
	// A Ticket's resend and link renewal by an event editor (a
	// Co-organizer's, docs/co-organizers.md): the basis check names them.
	20261126190000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_actor_basis_check'
		  AND convalidated AND pg_get_constraintdef(oid) LIKE '%ticket.link.renew%'
		  AND pg_get_constraintdef(oid) LIKE '%console%'`,
	// An Event's Co-organizer list in the Team audit record and its mails'
	// queue (docs/co-organizers.md): the action and Group checks name
	// co_organizer.*, the queue with its keys and indexes.
	20261127115000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_action_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%co_organizer.change%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_group_id_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%co_organizer.%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_group_path_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%co_organizer.%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_actor_basis_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%co_organizer.add%'
		)
		AND to_regclass('public.co_organizer_notifications') IS NOT NULL
		AND to_regclass('public.co_organizer_notifications_team_key') IS NOT NULL
		AND to_regclass('public.co_organizer_notifications_user_key') IS NOT NULL
		AND to_regclass('public.co_organizer_notifications_due_idx') IS NOT NULL
		AND to_regclass('public.co_organizer_notifications_user_idx') IS NOT NULL
		AND to_regclass('public.co_organizer_notifications_actor_idx') IS NOT NULL`,
	// Walk-in at the door (docs/walk-in.md): the guest's university,
	// department and grade with their checks, the entry source walk_in, and
	// the audit action ticket.walk_in with the basis door_staff. Rolling
	// back keeps the columns and puts back the checks without walk_in, so
	// the newer image runs the file again.
	20261127220000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.tickets') AND conname = 'tickets_guest_grade_check' AND convalidated
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.tickets') AND conname = 'tickets_guest_university_check' AND convalidated
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.tickets') AND conname = 'tickets_guest_department_check' AND convalidated
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.venue_entries') AND conname = 'venue_entries_source_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%walk_in%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_action_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%ticket.walk_in%'
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_actor_basis_check'
			  AND convalidated AND pg_get_constraintdef(oid) LIKE '%door_staff%'
		)`,
	// Who wrote a Check-in and the door's taken-back marks
	// (docs/venue-entry.md): the two columns with their check and guard,
	// and door_undos with its two guards.
	20261128120000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'ticket_checkins' AND column_name IN ('source', 'by_user_id')
		) = 2
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.ticket_checkins') AND conname = 'ticket_checkins_source_check' AND convalidated
		)
		AND EXISTS (
			SELECT 1 FROM pg_trigger
			WHERE tgrelid = to_regclass('public.ticket_checkins') AND tgname = 'ticket_checkins_require_active_writer' AND NOT tgisinternal
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.door_undos') AND conname = 'door_undos_kind_check' AND convalidated
		)
		AND (
			SELECT count(*) FROM pg_trigger
			WHERE tgrelid = to_regclass('public.door_undos') AND NOT tgisinternal
			  AND tgname IN ('door_undos_require_active_writer', 'door_undos_require_active_undoer')
		) = 2
		AND to_regclass('public.door_undos_event_idx') IS NOT NULL
		AND to_regclass('public.door_undos_undone_at_idx') IS NOT NULL
		AND to_regclass('public.ticket_checkins_by_user_idx') IS NOT NULL`,
	// A form mapping's details (docs/form-mappings.md#the-details): the four
	// question columns and their check, a respondent's four detail columns
	// and theirs.
	20261128010000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'event_form_mappings'
			  AND column_name IN ('phone_question', 'university_question', 'department_question', 'grade_question')
		) = 4
		AND (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'event_form_respondents'
			  AND column_name IN ('phone_number', 'university', 'department', 'grade')
		) = 4
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.event_form_mappings') AND conname = 'event_form_mappings_details_check' AND convalidated
		)
		AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.event_form_respondents') AND conname = 'event_form_respondents_details_check' AND convalidated
		)`,
	// A certificate's snapshot of its Event's Co-organizer teams
	// (docs/co-organizers.md).
	20261127120000: `
		SELECT 1 FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'certificates' AND column_name = 'co_organizer_teams'`,
	// The team workspace's meeting series and meetings
	// (docs/team-workspace.md): the four tables and the one meeting per
	// series and day.
	20261201120000: `
		SELECT 1
		WHERE to_regclass('public.team_meeting_series') IS NOT NULL
		  AND to_regclass('public.team_meeting_series_scope') IS NOT NULL
		  AND to_regclass('public.team_meetings') IS NOT NULL
		  AND to_regclass('public.team_meeting_scope') IS NOT NULL
		  AND to_regclass('public.team_meetings_occurrence_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_meetings') AND conname = 'team_meetings_status_check' AND convalidated
		  )`,
	// A team meeting's attendance (docs/team-workspace.md "Attendance"):
	// the meeting's five columns and their check, the four tables and the
	// one row per person.
	20261201130000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'team_meetings'
			  AND column_name IN ('opened_at', 'opened_by', 'closed_at', 'closed_by', 'code_secret')
		) = 5
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_meetings') AND conname = 'team_meetings_attendance_check' AND convalidated
		  )
		  AND to_regclass('public.team_meeting_attendance') IS NOT NULL
		  AND to_regclass('public.team_meeting_attendance_person_idx') IS NOT NULL
		  AND to_regclass('public.team_meeting_attendance_changes') IS NOT NULL
		  AND to_regclass('public.team_absence_notices') IS NOT NULL
		  AND to_regclass('public.team_checkin_failures') IS NOT NULL`,
	// A Team's tasks (docs/team-workspace.md "Tasks"): the seven tables,
	// the one assignment per person, the statement triggers that write the
	// submission files' Media attachments, and the role tables that know
	// their role.
	20261202120000: `
		SELECT 1
		WHERE to_regclass('public.team_tasks') IS NOT NULL
		  AND to_regclass('public.team_task_scope') IS NOT NULL
		  AND to_regclass('public.team_task_people') IS NOT NULL
		  AND to_regclass('public.team_task_assignments') IS NOT NULL
		  AND to_regclass('public.team_task_assignments_person_idx') IS NOT NULL
		  AND to_regclass('public.team_task_submissions') IS NOT NULL
		  AND to_regclass('public.team_task_submission_files') IS NOT NULL
		  AND to_regclass('public.team_task_comments') IS NOT NULL
		  AND (
			SELECT count(*) FROM (VALUES
				('team_task_submission_files_attachments_insert', 4),
				('team_task_submission_files_attachments_update', 16),
				('team_task_submission_files_attachments_delete', 8)
			) expected(trigger_name, trigger_type)
			JOIN pg_trigger actual
			  ON actual.tgrelid = to_regclass('public.team_task_submission_files')
			 AND actual.tgname = expected.trigger_name
			 AND actual.tgtype = expected.trigger_type
			 AND actual.tgenabled = 'O'
			 AND NOT actual.tgisinternal
			 AND actual.tgfoid = to_regprocedure('public.sync_core_media_attachments()')
			 AND strpos(encode(actual.tgargs, 'escape'), 'team_submission') > 0
		  ) = 3
		  AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_role_purposes'
			  AND prosrc LIKE '%(''core'', ''team_submission'', ''team_submission'')%'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_roles_without_legacy'
			  AND prosrc LIKE '%(''core'', ''team_submission'')%'
		  )`,
	20261203120000: `
		SELECT 1
		WHERE to_regclass('public.news') IS NOT NULL
		  AND to_regclass('public.news_versions') IS NOT NULL
		  AND to_regclass('public.news_version_media') IS NOT NULL
		  AND to_regclass('public.news_events') IS NOT NULL
		  AND to_regclass('public.news_versions_one_draft_idx') IS NOT NULL
		  AND to_regclass('public.news_events_owner_idx') IS NOT NULL
		  AND (
			SELECT count(*) FROM pg_constraint
			WHERE conrelid = to_regclass('public.news')
			  AND conname IN ('news_draft_version_fk', 'news_pending_version_fk', 'news_live_version_fk')
		  ) = 3
		  AND EXISTS (
			SELECT 1 FROM pg_trigger
			WHERE tgrelid = to_regclass('public.news_events')
			  AND tgname = 'news_events_append_only'
			  AND tgenabled = 'O'
			  AND NOT tgisinternal
		  )`,
	// A News version's Media (docs/news-workflow.md "Media"): the body's
	// images, the links' foreign key, the triggers that write the links
	// from the version and their Media attachments, the News Media's
	// detached window and the role tables that know the News roles.
	20261203183000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'news_versions' AND column_name = 'body_images'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.news_version_media') AND conname = 'news_version_media_media_fk'
		  )
		  AND (
			SELECT count(*) FROM pg_trigger
			WHERE NOT tgisinternal AND tgenabled = 'O'
			  AND (tgrelid = to_regclass('public.news_versions') AND tgname IN ('news_versions_media_insert', 'news_versions_media_update')
			    OR tgrelid = to_regclass('public.news_version_media') AND tgname IN ('news_version_media_attachments_insert',
			      'news_version_media_attachments_update', 'news_version_media_attachments_delete'))
		  ) = 5
		  AND EXISTS (
			SELECT 1 FROM pg_proc WHERE proname = 'media_attachment_status' AND prosrc LIKE '%news_image%'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_role_purposes'
			  AND prosrc LIKE '%(''core'', ''news_attachment'', ''news_file'')%'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_roles_without_legacy'
			  AND prosrc LIKE '%(''core'', ''news_attachment'')%'
		  )`,
	20261204120000: `
		SELECT 1
		WHERE to_regclass('public.news_notices') IS NOT NULL
		  AND to_regclass('public.news_versions_one_live_idx') IS NOT NULL
		  AND to_regclass('public.news_versions_due_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'news' AND column_name = 'expired_at')
		  AND (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'news_versions'
			  AND column_name IN ('approval', 'restricted_from_version_id', 'approved_publish_at', 'approved_featured_until',
				'published_at', 'reminded_at', 'featured_ended_at')
		  ) = 7
		  AND (
			SELECT count(*) FROM pg_constraint
			WHERE conrelid = to_regclass('public.news_versions')
			  AND conname IN ('news_versions_approval_check', 'news_versions_restricted_from_fk')
		  ) = 2
		  AND (
			SELECT count(*) FROM pg_trigger
			WHERE NOT tgisinternal AND tgenabled = 'O'
			  AND (tgrelid = to_regclass('public.news_versions')
				  AND tgname IN ('news_versions_frozen', 'news_versions_guard', 'news_versions_pointers_check')
				OR tgrelid = to_regclass('public.news') AND tgname = 'news_pointers_check')
		  ) = 4
		  AND to_regprocedure('public.news_version_publishable(uuid)') IS NOT NULL
		  AND to_regprocedure('public.news_version_narrows(news_versions)') IS NOT NULL`,
	// A restrictive change's check holds its Media and terms too
	// (docs/news-workflow.md "Guards in the database").
	20261205120000: `
		SELECT 1 FROM pg_proc
		WHERE proname = 'news_version_narrows'
		  AND prosrc LIKE '%r.approval IS NOT NULL AND r.state IN (''live'', ''superseded'')%'
		  AND prosrc LIKE '%news_jsonb_subsequence(v.gallery, r.gallery)%'
		  AND prosrc LIKE '%v.approved_publish_at IS NOT DISTINCT FROM%'`,
	// The News publisher (docs/news-workflow.md "Publisher"): the outbox and
	// its guard, the consistency checks, the record's digest and failure
	// time, the publisher's notice kind.
	20261205130000: `
		SELECT 1
		WHERE to_regclass('public.news_publications') IS NOT NULL
		  AND to_regclass('public.news_publications_due_idx') IS NOT NULL
		  AND to_regclass('public.news_consistency_checks') IS NOT NULL
		  AND to_regclass('public.news_consistency_checks_night_idx') IS NOT NULL
		  AND (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'news' AND column_name IN ('inscribed_digest', 'sync_failing_since')
		  ) = 2
		  AND EXISTS (
			SELECT 1 FROM pg_trigger
			WHERE tgrelid = to_regclass('public.news_publications') AND tgname = 'news_publications_guard'
			  AND tgenabled = 'O' AND NOT tgisinternal
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.news_notices') AND conname = 'news_notices_kind_check'
			  AND pg_get_constraintdef(oid) LIKE '%sync_drift%'
		  )
		  AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'news_publications' AND column_name = 'overwritten'
		  )`,
	20261206090000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'users' AND column_name IN ('welcome_tried_at', 'welcome_try_id')
		) = 2`,
	// core's own Integration events (docs/core-events.md): the outbox, the
	// record of people's relations, its marks and runs, and the erasure
	// request's mark.
	20261206140000: `
		SELECT 1
		WHERE to_regclass('public.core_event_outbox') IS NOT NULL
		  AND to_regclass('public.core_event_outbox_due_idx') IS NOT NULL
		  AND to_regclass('public.member_states') IS NOT NULL
		  AND to_regclass('public.member_state_checks') IS NOT NULL
		  AND to_regclass('public.member_state_checks_due_idx') IS NOT NULL
		  AND to_regclass('public.member_state_runs') IS NOT NULL
		  AND to_regclass('public.member_state_version') IS NOT NULL
		  AND (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND (table_name, column_name) IN
			  (('member_state_checks', 'lease'), ('member_state_checks', 'created_at'), ('member_state_runs', 'enabled'))
		  ) = 3
		  AND EXISTS (
			SELECT 1 FROM pg_trigger
			WHERE tgrelid = to_regclass('public.account_deletion_requests') AND tgname = 'member_state_mark_erasure'
			  AND tgenabled = 'O' AND NOT tgisinternal
		  )`,
	// The name search's folding function and its two indexes.
	20261206160000: `
		SELECT 1
		WHERE to_regprocedure('public.core_name_fold(text)') IS NOT NULL
		  AND to_regclass('public.users_first_name_fold_idx') IS NOT NULL
		  AND to_regclass('public.users_last_name_fold_idx') IS NOT NULL`,
	20261206180000: `SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'member_states' AND column_name = 'disabled'`,
	// "Görseli kaldır" (docs/news-workflow.md "Media"): the removals, the
	// trigger that unlinks a removed Media, and the link function that
	// leaves it out.
	20261207120000: `
		SELECT 1
		WHERE to_regclass('public.news_media_removals') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_trigger
			WHERE tgrelid = to_regclass('public.news_media_removals') AND tgname = 'news_media_removals_unlink'
			  AND tgenabled = 'O' AND NOT tgisinternal
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_proc WHERE proname = 'sync_news_version_media' AND prosrc LIKE '%news_media_removals%'
		  )`,
	// The mail outbox (docs/mail-outbox.md): the table and the index a
	// waiting row is unique by.
	20261207140000: `
		SELECT 1
		WHERE to_regclass('public.mail_outbox') IS NOT NULL
		  AND to_regclass('public.mail_outbox_waiting_key') IS NOT NULL
		  AND to_regclass('public.mail_outbox_auto_finalized_key') IS NOT NULL`,
	// The Event notification choices (docs/communication-preferences.md): the
	// channel check takes 'push' and the category check scope 'event'.
	20261219120000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM pg_constraint
			WHERE conrelid = to_regclass('public.communication_preferences')
			  AND ((conname = 'communication_preferences_channel_check' AND pg_get_constraintdef(oid) LIKE '%''push''%')
				OR (conname = 'communication_preferences_category_check' AND pg_get_constraintdef(oid) LIKE '%''event''%'))
		) = 2`,
	20261219150000: `
		SELECT 1
		WHERE to_regclass('public.problem_reports') IS NOT NULL
		  AND to_regclass('public.problem_reports_mine_idx') IS NOT NULL
		  AND to_regclass('public.problem_reports_age_idx') IS NOT NULL
		  AND to_regclass('public.problem_reports_responder_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_constraint WHERE conrelid = to_regclass('public.problem_reports')
			  AND contype = 'u' AND pg_get_constraintdef(oid) = 'UNIQUE (reporter_id, request_hash)'
		  )
		  -- Deleting an account row deletes its reports and forgets it as a
		  -- responder on everyone else's.
		  AND 2 = (
			SELECT count(*) FROM (VALUES
				('problem_reports_reporter_id_fkey', 'FOREIGN KEY (reporter_id) REFERENCES users(id) ON DELETE CASCADE'),
				('problem_reports_answered_by_fkey', 'FOREIGN KEY (answered_by) REFERENCES users(id) ON DELETE SET NULL')
			) expected(constraint_name, definition)
			JOIN pg_constraint actual
			  ON actual.conrelid = to_regclass('public.problem_reports')
			 AND actual.conname = expected.constraint_name
			WHERE actual.contype = 'f' AND actual.convalidated
			  AND pg_get_constraintdef(actual.oid) = expected.definition
		  )
		  AND 2 = (
			SELECT count(*) FROM (VALUES
				('problem_reports_reporter', 'reporter_id'),
				('problem_reports_responder', 'answered_by')
			) expected(trigger_name, column_name)
			JOIN pg_trigger actual ON actual.tgname = expected.trigger_name
			JOIN pg_attribute attribute
			  ON attribute.attrelid = actual.tgrelid AND attribute.attname = expected.column_name
			WHERE actual.tgrelid = to_regclass('public.problem_reports')
			  AND actual.tgtype = 23
			  AND actual.tgenabled = 'O' AND NOT actual.tgisinternal
			  AND actual.tgqual IS NULL
			  AND actual.tgfoid = to_regprocedure('public.require_active_account_reference()')
			  AND actual.tgattr::text = attribute.attnum::text
			  AND encode(actual.tgargs, 'hex') = encode(convert_to(expected.column_name, 'UTF8'), 'hex') || '00'
		  )`,
	20261219151000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM pg_constraint WHERE conrelid=to_regclass('public.mail_outbox')
			  AND conname='mail_outbox_kind_check'
			  AND pg_get_constraintdef(oid) LIKE '%''problem_answered''%'
			  AND pg_get_constraintdef(oid) LIKE '%''consent_confirmation''%'
			  AND pg_get_constraintdef(oid) LIKE '%''certificate_auto_finalized''%'
		  )`,
	// The Event message queue, its delivery ledger and the Team audit checks.
	20261219160000: `
		SELECT 1
		WHERE to_regclass('public.event_messages') IS NOT NULL
		  AND to_regclass('public.event_message_sends') IS NOT NULL
		  AND to_regclass('public.event_messages_request_key') IS NOT NULL
		  AND to_regclass('public.event_messages_ready_idx') IS NOT NULL
		  AND to_regclass('public.event_messages_event_idx') IS NOT NULL
		  AND to_regclass('public.event_messages_age_idx') IS NOT NULL
		  AND to_regclass('public.event_message_sends_ticket_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_attribute
			WHERE attrelid = to_regclass('public.event_message_sends') AND attname = 'delivered'
			  AND NOT attisdropped AND attnotnull
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.event_messages')
			  AND conname = 'event_messages_request_author_check' AND convalidated AND contype = 'c'
			  AND regexp_replace(pg_get_constraintdef(oid), '[()[:space:]]', '', 'g')
					= 'CHECKrequest_hashISNULLORcreated_byISNOTNULL'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_trigger t
			JOIN pg_proc p ON p.oid = t.tgfoid
			JOIN pg_attribute a ON a.attrelid = t.tgrelid AND a.attname = 'created_by'
			JOIN pg_attribute h ON h.attrelid = t.tgrelid AND h.attname = 'request_hash'
			WHERE t.tgrelid = to_regclass('public.event_messages')
			  AND t.tgname = 'event_messages_require_active_author'
			  AND t.tgtype = 23 AND t.tgenabled = 'O' AND t.tgqual IS NULL
			  AND NOT t.tgisinternal AND t.tgnargs = 0
			  AND t.tgattr::text = a.attnum::text || ' ' || h.attnum::text
			  AND t.tgfoid = to_regprocedure('public.event_messages_guard_author()')
			  AND p.prolang = (SELECT oid FROM pg_language WHERE lanname='plpgsql')
			  AND btrim(regexp_replace(p.prosrc, '[[:space:]]+', ' ', 'g')) =
				  btrim(regexp_replace($guard$
BEGIN
    IF NEW.created_by IS NULL THEN
        RETURN NEW;
    END IF;
    PERFORM pg_advisory_xact_lock(hashtextextended(NEW.created_by::TEXT, 6001410475649093715));
    IF EXISTS (
        SELECT 1 FROM public.users WHERE id = NEW.created_by AND account_state <> 'active'
    ) OR EXISTS (
        SELECT 1 FROM public.account_deletion_requests WHERE subject_id = NEW.created_by
    ) THEN
        RAISE EXCEPTION 'account subject is not active'
			USING ERRCODE = '23514', CONSTRAINT = 'active_account_reference';
    END IF;
    RETURN NEW;
END
$guard$, '[[:space:]]+', ' ', 'g'))
		  )
		  AND (
			SELECT count(*) FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records')
			  AND conname IN ('team_audit_records_action_check', 'team_audit_records_actor_basis_check',
				'team_audit_records_group_id_check', 'team_audit_records_group_path_check')
			  AND pg_get_constraintdef(oid) LIKE '%event.message.send%'
			  AND pg_get_constraintdef(oid) LIKE '%event.message.cancel%'
		  ) = 4`,
	// The four checks 20261219160000 widened NOT VALID, validated.
	20261219161000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records')
			  AND conname IN ('team_audit_records_action_check', 'team_audit_records_actor_basis_check',
				'team_audit_records_group_id_check', 'team_audit_records_group_path_check')
			  AND convalidated
		  ) = 4`,
	20261219170000: `
		SELECT 1
		WHERE to_regclass('public.problem_report_images') IS NOT NULL
		  AND 3 = (
			SELECT count(*) FROM pg_attribute
			WHERE attrelid = to_regclass('public.problem_report_images') AND attnotnull AND NOT attisdropped
			  AND ((attname IN ('report_id','media_id') AND atttypid = 'uuid'::regtype)
			    OR (attname = 'position' AND atttypid = 'integer'::regtype))
		  )
		  AND 5 = (
			SELECT count(DISTINCT pg_get_constraintdef(oid))
			FROM pg_constraint
			WHERE conrelid = to_regclass('public.problem_report_images') AND convalidated
			  AND replace(pg_get_constraintdef(oid), '"', '') IN (
			    'PRIMARY KEY (report_id, position)', 'UNIQUE (media_id)',
			    'FOREIGN KEY (report_id) REFERENCES problem_reports(id) ON DELETE CASCADE',
			    'FOREIGN KEY (media_id) REFERENCES media(id)',
			    'CHECK (((position >= 0) AND (position <= 2)))')
		  )
		  AND 6 = (
			SELECT count(*) FROM (VALUES
				('attachments_insert', 4, 'sync_core_media_attachments()', NULL, 'new_owners'),
				('attachments_update', 16, 'sync_core_media_attachments()', 'old_owners', 'new_owners'),
				('attachments_delete', 8, 'sync_core_media_attachments()', 'old_owners', NULL),
				('require_current', 23, 'require_problem_report_image()', NULL, NULL),
				('expire_update', 16, 'expire_problem_report_images()', 'old_owners', NULL),
				('expire_delete', 8, 'expire_problem_report_images()', 'old_owners', NULL)
			) expected(suffix, trigger_type, fn, old_name, new_name)
			JOIN pg_trigger actual ON actual.tgname = 'problem_report_images_' || expected.suffix
			WHERE actual.tgrelid = to_regclass('public.problem_report_images')
			  AND actual.tgtype = expected.trigger_type AND actual.tgenabled = 'O'
			  AND NOT actual.tgisinternal AND actual.tgqual IS NULL AND actual.tgattr::text = ''
			  AND actual.tgfoid = to_regprocedure('public.' || expected.fn)
			  AND actual.tgoldtable::text IS NOT DISTINCT FROM expected.old_name
			  AND actual.tgnewtable::text IS NOT DISTINCT FROM expected.new_name
			  AND encode(actual.tgargs, 'hex') = CASE WHEN expected.fn = 'sync_core_media_attachments()'
			    THEN encode(convert_to('problem_report','UTF8'),'hex') || '00'
			      || encode(convert_to('problem_report_image','UTF8'),'hex') || '00'
			      || encode(convert_to('report_id','UTF8'),'hex') || '00'
			      || encode(convert_to('media_id','UTF8'),'hex') || '00'
			    ELSE '' END
		  )
		  AND 2 = (
			SELECT count(*) FROM (VALUES
				('require_problem_report_image()', $guard$
BEGIN
    IF TG_OP = 'UPDATE' AND NEW.media_id = OLD.media_id AND NEW.report_id = OLD.report_id THEN
        RETURN NEW;
    END IF;

    PERFORM 1 FROM media m JOIN problem_reports r ON r.id = NEW.report_id
    WHERE m.id = NEW.media_id AND m.uploaded_by = r.reporter_id
      AND m.purpose = 'problem_report_image' AND m.visibility = 'private'
      AND m.kind = 'IMAGE' AND m.file_type IN ('image/jpeg', 'image/png')
      AND m.status = 'pending' AND m.scan_result = 'clean'
      AND m.expires_at > clock_timestamp()
      AND m.deleted_at IS NULL AND m.blob_purge_started_at IS NULL AND m.blob_purged_at IS NULL
    FOR UPDATE OF m;
    IF NOT FOUND OR EXISTS (SELECT 1 FROM media_attachments WHERE media_id = NEW.media_id) THEN
        RAISE EXCEPTION 'invalid report image'
            USING ERRCODE = '23514', CONSTRAINT = 'problem_report_image_invalid';
    END IF;
    RETURN NEW;
END
$guard$),
				('expire_problem_report_images()', $guard$
BEGIN
    UPDATE media m SET expires_at = statement_timestamp(), updated_at = statement_timestamp()
    FROM old_owners o
    WHERE o.media_id = m.id AND m.purpose = 'problem_report_image' AND m.status = 'detached'
      AND NOT EXISTS (SELECT 1 FROM media_attachments a WHERE a.media_id = m.id)
      AND NOT EXISTS (SELECT 1 FROM problem_report_images i WHERE i.media_id = m.id);
    RETURN NULL;
END
$guard$)
			) expected(fn, body)
			JOIN pg_proc actual ON actual.oid = to_regprocedure('public.' || expected.fn)
			WHERE actual.prorettype = 'trigger'::regtype
			  AND actual.prolang = (SELECT oid FROM pg_language WHERE lanname = 'plpgsql')
			  AND btrim(regexp_replace(actual.prosrc, '[[:space:]]+', ' ', 'g')) =
			      btrim(regexp_replace(expected.body, '[[:space:]]+', ' ', 'g'))
		  )
		  AND EXISTS (SELECT 1 FROM media_role_purposes()
		    WHERE owner_service='core' AND role='problem_report_image' AND purpose='problem_report_image')
		  AND EXISTS (SELECT 1 FROM media_roles_without_legacy()
		    WHERE owner_service='core' AND role='problem_report_image')`,
	// Team notices of new problem reports count reports per app and team.
	20261219180000: `
		SELECT 1
		WHERE to_regclass('public.problem_report_team_notices_open_key') IS NOT NULL
		  AND to_regclass('public.problem_report_team_notices_sealed_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_constraint WHERE conrelid=to_regclass('public.mail_outbox')
			  AND conname='mail_outbox_kind_check'
			  AND pg_get_constraintdef(oid) LIKE '%''problem_reported''%'
			  AND pg_get_constraintdef(oid) LIKE '%''problem_answered''%'
			  AND pg_get_constraintdef(oid) LIKE '%''consent_confirmation''%'
			  AND pg_get_constraintdef(oid) LIKE '%''certificate_auto_finalized''%'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_constraint WHERE conrelid=to_regclass('public.problem_report_team_notices')
			  AND contype='c' AND convalidated
			  AND pg_get_constraintdef(oid) = 'CHECK (((sealed_at IS NOT NULL) OR (recipients IS NULL)))'
		  )`,
	// The kind check 20261219180000 widened NOT VALID, validated.
	20261219181000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid=to_regclass('public.mail_outbox')
		  AND conname='mail_outbox_kind_check' AND convalidated
		  AND pg_get_constraintdef(oid) LIKE '%''problem_reported''%'`,
	// Which way a certificate mail goes (docs/certificate-mail.md, "To the
	// inbox").
	20261222100000: `SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'certificate_mails' AND column_name = 'via_notification'`,
	// The mail_outbox kinds of a task's notices and the Team work choice
	// (docs/team-workspace.md, "Task notifications").
	20261222120000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM pg_constraint WHERE conrelid = to_regclass('public.mail_outbox')
			  AND conname = 'mail_outbox_kind_check' AND pg_get_constraintdef(oid) LIKE '%''task_reviewed''%')
		  AND EXISTS (
			SELECT 1 FROM pg_constraint WHERE conrelid = to_regclass('public.communication_preferences')
			  AND conname = 'communication_preferences_category_check' AND pg_get_constraintdef(oid) LIKE '%''calisma''%')`,
	// The checks 20261222120000 widened NOT VALID, validated.
	20261222121000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM pg_constraint WHERE conrelid = to_regclass('public.mail_outbox')
			  AND conname = 'mail_outbox_kind_check' AND convalidated AND pg_get_constraintdef(oid) LIKE '%''task_reviewed''%')
		  AND EXISTS (
			SELECT 1 FROM pg_constraint WHERE conrelid = to_regclass('public.communication_preferences')
			  AND conname = 'communication_preferences_category_check' AND convalidated AND pg_get_constraintdef(oid) LIKE '%''calisma''%')`,
	// Account security notices (docs/account-security-notices.md): the
	// notices, the addresses they are found by and their mail_outbox kind.
	20261222130000: `
		SELECT 1
		WHERE to_regclass('public.account_security_notices_user_idx') IS NOT NULL
		  AND to_regclass('public.account_security_comparison') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM information_schema.columns WHERE table_schema='public'
			  AND table_name='account_security_addresses' AND column_name='held_until'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_constraint WHERE conrelid=to_regclass('public.mail_outbox')
			  AND conname='mail_outbox_kind_check'
			  AND pg_get_constraintdef(oid) LIKE '%''security_notice''%'
			  AND pg_get_constraintdef(oid) LIKE '%''task_reviewed''%'
		  )`,
	// The kind check 20261222130000 widened NOT VALID, validated.
	20261222131000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid=to_regclass('public.mail_outbox')
		  AND conname='mail_outbox_kind_check' AND convalidated
		  AND pg_get_constraintdef(oid) LIKE '%''security_notice''%'`,
	// The mail_outbox kinds of a person's own records (docs/record-notices.md).
	20261222140000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid=to_regclass('public.mail_outbox')
		  AND conname='mail_outbox_kind_check'
		  AND pg_get_constraintdef(oid) LIKE '%''competition_entry_removed''%'`,
	// The kind check 20261222140000 widened NOT VALID, validated.
	20261222141000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid=to_regclass('public.mail_outbox')
		  AND conname='mail_outbox_kind_check' AND convalidated
		  AND pg_get_constraintdef(oid) LIKE '%''competition_entry_removed''%'`,
	// A team meeting's minutes (docs/team-workspace.md "Minutes").
	20261222180000: `
		SELECT 1 WHERE to_regclass('public.team_meeting_minutes') IS NOT NULL
		  AND to_regclass('public.team_action_item_requests') IS NOT NULL`,
	// When the retention sweep took the person off a row.
	20261222181000: `
		SELECT 1 FROM information_schema.columns
		WHERE table_schema = 'public' AND column_name = 'person_removed_at'
		  AND table_name IN ('team_meeting_attendance', 'team_task_assignments')
		HAVING count(*) = 2`,
	// A Team's polls (docs/team-workspace.md "Polls").
	20261222190000: `
		SELECT 1 WHERE to_regclass('public.team_polls_open_idx') IS NOT NULL
		  AND to_regclass('public.team_poll_scope') IS NOT NULL
		  AND to_regclass('public.team_poll_options') IS NOT NULL
		  AND to_regclass('public.team_poll_votes_user_idx') IS NOT NULL
		  AND to_regclass('public.team_poll_option_totals') IS NOT NULL`,
	// The Team audit record's workspace.export (docs/team-workspace.md
	// "Report").
	20261222200000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_action_check'
		  AND pg_get_constraintdef(oid) LIKE '%''workspace.export''%'`,
	// The check 20261222200000 widened NOT VALID, validated.
	20261222201000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.team_audit_records') AND conname = 'team_audit_records_action_check'
		  AND convalidated AND pg_get_constraintdef(oid) LIKE '%''workspace.export''%'`,
	// The Competitions' lifecycle record, with its kinds and the triggers
	// that keep it append-only and its actor an active account.
	20261223100000: `
		SELECT 1
		WHERE to_regclass('public.competition_audit_events') IS NOT NULL
		  AND to_regclass('public.competition_audit_events_competition_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.competition_audit_events')
			  AND conname = 'competition_audit_events_kind_check'
			  AND pg_get_constraintdef(oid) LIKE '%''copied_from''%'
		  )
		  AND (
			SELECT count(*) FROM pg_trigger
			WHERE tgrelid = to_regclass('public.competition_audit_events') AND NOT tgisinternal
			  AND tgname IN ('competition_audit_events_append_only', 'competition_audit_events_require_active_actor')
		  ) = 2`,
	// What a Competition's adjustment rests on: its writer's and revoker's
	// basis, and whom a tiebreak decides over.
	20261223110000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'competition_adjustments'
			  AND column_name IN ('actor_basis', 'revoked_basis', 'ahead_of')
		  ) = 3
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.competition_adjustments')
			  AND conname = 'competition_adjustments_revoked_basis_revoked'
		  )`,
	// Who changed a Competition Entrant's status, on what right and when,
	// and the revoked score a ledger row brings back.
	20261223120000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public'
			  AND ((table_name = 'competition_entrants' AND column_name IN ('status_changed_by', 'status_changed_at', 'status_basis'))
				OR (table_name = 'competition_submissions' AND column_name IN ('restores_id', 'restore_reason')))
		  ) = 5
		  AND EXISTS (
			SELECT 1 FROM pg_trigger
			WHERE tgrelid = to_regclass('public.competition_entrants') AND NOT tgisinternal
			  AND tgname = 'competition_entrants_require_active_status_changer'
		  )
		  AND (
			SELECT count(*) FROM pg_constraint
			WHERE (conrelid = to_regclass('public.competition_entrants') AND conname = 'competition_entrants_status_changed_by_fkey')
			   OR (conrelid = to_regclass('public.competition_submissions')
				AND conname IN ('competition_submissions_restores_id_fkey', 'competition_submissions_restore_has_reason'))
		  ) = 3`,
	// The constraints 20261223120000 added NOT VALID, validated.
	20261223121000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM pg_constraint
			WHERE convalidated
			  AND ((conrelid = to_regclass('public.competition_entrants') AND conname = 'competition_entrants_status_changed_by_fkey')
				OR (conrelid = to_regclass('public.competition_submissions')
					AND conname IN ('competition_submissions_restores_id_fkey', 'competition_submissions_restore_has_reason')))
		  ) = 3`,
	// Team invitations (docs/team-invitations.md): the invitations, their two
	// account guards and the club-wide count of an address.
	20261223130000: `
		SELECT 1
		WHERE to_regclass('public.team_invitations_mail_idx') IS NOT NULL
		  AND to_regclass('public.team_invitations_open_idx') IS NOT NULL
		  AND to_regclass('public.team_invitations_decline_idx') IS NOT NULL
		  AND to_regclass('public.team_invitation_address_counts_day_idx') IS NOT NULL
		  AND (
			SELECT count(*) FROM pg_trigger WHERE tgrelid = to_regclass('public.team_invitations')
			  AND tgname IN ('team_invitations_inviter', 'team_invitations_accepted')
		  ) = 2`,
	// One adjustment per author and Idempotency-Key of a Competition.
	20261223140000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.competition_adjustments') AND convalidated
			  AND conname = 'competition_adjustments_request_hash_check')
		  AND EXISTS (
			SELECT 1 FROM pg_index
			WHERE indexrelid = to_regclass('public.competition_adjustments_request_key') AND indisunique AND indisvalid
			  AND pg_get_indexdef(indexrelid) LIKE '%(competition_id, recorded_by, request_hash) WHERE (request_hash IS NOT NULL)')`,
	// The attendance display links.
	20261223141000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.attendance_displays') AND conname = 'attendance_displays_key_hash_key')
		  AND to_regclass('public.attendance_displays_event_idx') IS NOT NULL
		  AND to_regclass('public.attendance_displays_session_idx') IS NOT NULL`,
	// The messages core owes the sites that show a News.
	20261223142000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.news_revalidations') AND conname = 'news_revalidations_event_check')
		  AND to_regclass('public.news_revalidations_due_idx') IS NOT NULL`,
	// The learning path and the resource library: the tables, the one
	// completion per person, the statement triggers that write a resource's
	// Media attachment, and the role tables that know its role.
	20261223150000: `
		SELECT 1
		WHERE to_regclass('public.team_courses') IS NOT NULL
		  AND to_regclass('public.team_course_scope') IS NOT NULL
		  AND to_regclass('public.team_course_modules') IS NOT NULL
		  AND to_regclass('public.team_module_progress_person_idx') IS NOT NULL
		  AND to_regclass('public.team_module_progress_user_idx') IS NOT NULL
		  AND to_regclass('public.team_resources') IS NOT NULL
		  AND to_regclass('public.team_resource_scope') IS NOT NULL
		  AND (
			SELECT count(*) FROM (VALUES
				('team_resources_attachments_insert', 4),
				('team_resources_attachments_update', 16),
				('team_resources_attachments_delete', 8)
			) expected(trigger_name, trigger_type)
			JOIN pg_trigger actual
			  ON actual.tgrelid = to_regclass('public.team_resources')
			 AND actual.tgname = expected.trigger_name
			 AND actual.tgtype = expected.trigger_type
			 AND actual.tgenabled = 'O'
			 AND NOT actual.tgisinternal
			 AND actual.tgfoid = to_regprocedure('public.sync_core_media_attachments()')
			 AND strpos(encode(actual.tgargs, 'escape'), 'team_resource') > 0
		  ) = 3
		  AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_role_purposes'
			  AND prosrc LIKE '%(''core'', ''team_resource'', ''team_resource'')%'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_roles_without_legacy'
			  AND prosrc LIKE '%(''core'', ''team_resource'')%'
		  )`,
	// The Media role of a Team's logo (docs/team-delegation.md, "Team
	// profile").
	20261223160000: `
		SELECT 1
		WHERE EXISTS (SELECT 1 FROM media_role_purposes()
		    WHERE owner_service='core' AND role='team_logo' AND purpose='team_logo')
		  AND EXISTS (SELECT 1 FROM media_roles_without_legacy()
		    WHERE owner_service='core' AND role='team_logo')`,
	// The day's summary (docs/attendance-mail.md): the Event's switch, the
	// queue's kind and its two columns, the planned days and since when.
	20261223170000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'events' AND column_name = 'attendance_summary_mail')
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.attendance_mails') AND conname = 'attendance_mails_event_day_fkey')
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.attendance_mails') AND conname = 'attendance_mails_kind_check'
			  AND pg_get_constraintdef(oid) LIKE '%''summary''%' AND pg_get_constraintdef(oid) LIKE '%lead_ticket_id%')
		  AND to_regclass('public.attendance_summary_days') IS NOT NULL
		  AND to_regclass('public.attendance_summary_since') IS NOT NULL`,
	// The key and the check 20261223170000 left NOT VALID, validated.
	20261223171000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM pg_constraint
			WHERE conrelid = to_regclass('public.attendance_mails') AND convalidated
			  AND (conname = 'attendance_mails_event_day_fkey'
				OR (conname = 'attendance_mails_kind_check' AND pg_get_constraintdef(oid) LIKE '%''summary''%'))
		) = 2`,
	// One summary a Ticket a day, valid.
	20261223172000: `
		SELECT 1 FROM pg_index i
		WHERE i.indexrelid = to_regclass('public.attendance_mails_summary_key')
		  AND i.indrelid = to_regclass('public.attendance_mails')
		  AND i.indisvalid AND i.indisunique AND i.indpred IS NOT NULL`,
	20261223180000: `
		SELECT 1 FROM (VALUES
			(to_regclass('public.access_reviews_one_open_idx')), (to_regclass('public.access_reviews_yearly_idx')),
			(to_regclass('public.access_review_items_member_idx')), (to_regclass('public.access_review_items_assignment_idx')),
			(to_regclass('public.access_review_items_user_idx')), (to_regclass('public.access_review_items_decider_idx'))
		) AS index(found)
		HAVING count(found) = 6 AND (SELECT count(*) FROM pg_trigger
			WHERE tgname IN ('access_reviews_creator', 'access_review_items_decider')
			  AND tgrelid IN (to_regclass('public.access_reviews'), to_regclass('public.access_review_items'))) = 2`,
	20261223181000: `
		SELECT 1
		WHERE to_regclass('public.access_review_mails_due_idx') IS NOT NULL
		  AND to_regclass('public.access_review_mails_recipient_idx') IS NOT NULL
		  AND EXISTS (SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'access_reviews' AND column_name = 'last_notice')`,
	// One row per Entrant of a bulk score write's Idempotency-Key.
	20261223190000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.competition_submissions') AND convalidated
			  AND conname = 'competition_submissions_request_hash_check')
		  AND EXISTS (
			SELECT 1 FROM pg_index
			WHERE indexrelid = to_regclass('public.competition_submissions_request_key') AND indisunique AND indisvalid
			  AND pg_get_indexdef(indexrelid) LIKE '%(competition_id, recorded_by, request_hash, entrant_id) WHERE (request_hash IS NOT NULL)')`,
	// Access requests (docs/access-requests.md): the table and its two
	// account guards.
	20261223200000: `
		SELECT 1
		WHERE to_regclass('public.access_requests_open_idx') IS NOT NULL
		  AND to_regclass('public.access_requests_decided_idx') IS NOT NULL
		  AND (
			SELECT count(*) FROM pg_trigger WHERE tgrelid = to_regclass('public.access_requests')
			  AND tgname IN ('access_requests_requester', 'access_requests_decided')
		  ) = 2`,
	// The access request mails, the approvers' turns and the reminder's mark
	// (docs/access-requests.md).
	20261223201000: `
		SELECT 1 FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'access_requests' AND column_name = 'reminded_at'
		  AND to_regclass('public.access_request_approvers') IS NOT NULL
		  AND to_regclass('public.access_request_mails_due_idx') IS NOT NULL
		  AND to_regclass('public.access_request_mails_request_idx') IS NOT NULL
		  AND to_regclass('public.access_request_mails_recipient_idx') IS NOT NULL`,
	// A Competition's published results, their rows, the triggers that keep
	// both as published, whether the public pages may show them, and the
	// Entrants whose name they do not show.
	20261223210000: `
		SELECT 1
		WHERE to_regclass('public.competition_results') IS NOT NULL
		  AND to_regclass('public.competition_result_rows') IS NOT NULL
		  AND to_regclass('public.competition_result_rows_entrant_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'competitions' AND column_name = 'public_results' AND is_nullable = 'NO'
		  )
		  AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'competition_entrants' AND column_name = 'name_hidden' AND is_nullable = 'NO'
		  )
		  AND (
			SELECT count(*) FROM pg_trigger
			WHERE NOT tgisinternal
			  AND ((tgrelid = to_regclass('public.competition_results')
					AND tgname IN ('competition_results_append_only', 'competition_results_require_active_publisher'))
				OR (tgrelid = to_regclass('public.competition_result_rows') AND tgname = 'competition_result_rows_append_only'))
		  ) = 3`,
	// How the Teams stand (docs/team-workspace.md "Team status").
	20261223220000: `SELECT 1 WHERE to_regclass('public.team_status_updates_team_idx') IS NOT NULL`,
	// The Competitions' public addresses, made by the database.
	20261223230000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'competitions' AND column_name = 'slug' AND is_nullable = 'NO'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_index
			WHERE indexrelid = to_regclass('public.competitions_slug_key') AND indisunique AND indisvalid
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_trigger
			WHERE NOT tgisinternal AND tgrelid = to_regclass('public.competitions') AND tgname = 'competitions_set_slug'
		  )`,
	// The Series, the Competitions in them and their own audit rows.
	20261224000000: `
		SELECT 1
		WHERE to_regclass('public.competition_series') IS NOT NULL
		  AND to_regclass('public.competition_series_periods') IS NOT NULL
		  AND to_regclass('public.competition_series_owner_team_idx') IS NOT NULL
		  AND to_regclass('public.competitions_series_idx') IS NOT NULL
		  AND to_regclass('public.competition_audit_events_series_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'competitions' AND column_name = 'series_id'
		  )
		  AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'competition_audit_events' AND column_name = 'competition_id' AND is_nullable = 'YES'
		  )
		  AND (
			SELECT count(*) FROM pg_constraint
			WHERE (conrelid = to_regclass('public.competitions') AND conname = 'competitions_series_id_fkey')
			   OR (conrelid = to_regclass('public.competition_audit_events')
				AND conname IN ('competition_audit_events_series_id_fkey', 'competition_audit_events_subject_check'))
		  ) = 3
		  AND (
			SELECT count(*) FROM pg_trigger
			WHERE NOT tgisinternal AND tgrelid = to_regclass('public.competition_series')
			  AND tgname IN ('competition_series_require_active_creator', 'competition_series_require_active_archiver')
		  ) = 2`,
	// The constraints 20261224000000 added NOT VALID, validated.
	20261224000100: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM pg_constraint
			WHERE convalidated
			  AND ((conrelid = to_regclass('public.competitions') AND conname = 'competitions_series_id_fkey')
				OR (conrelid = to_regclass('public.competition_audit_events')
					AND conname IN ('competition_audit_events_series_id_fkey', 'competition_audit_events_subject_check')))
		  ) = 3`,
	// The Teams' notices (docs/team-workspace.md "Notices").
	20261224010000: `
		SELECT 1
		WHERE to_regclass('public.team_notices_team_idx') IS NOT NULL
		  AND to_regclass('public.team_notices_archived_idx') IS NOT NULL
		  AND to_regclass('public.team_notice_scope') IS NOT NULL`,
	// The notices of a Team's work and their mail_outbox kinds
	// (docs/team-workspace.md "Work notifications").
	20261224011000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid=to_regclass('public.mail_outbox')
		  AND conname='mail_outbox_kind_check'
		  AND pg_get_constraintdef(oid) LIKE '%''team_status_reminder''%'
		  AND to_regclass('public.team_work_notices_once_idx') IS NOT NULL
		  AND to_regclass('public.team_work_notices_ref_idx') IS NOT NULL
		  AND to_regclass('public.team_work_notices_created_idx') IS NOT NULL`,
	// The kind check 20261224011000 widened NOT VALID, validated.
	20261224012000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid=to_regclass('public.mail_outbox')
		  AND conname='mail_outbox_kind_check' AND convalidated
		  AND pg_get_constraintdef(oid) LIKE '%''team_status_reminder''%'`,
	// A changed meeting's notice: what its people knew, and its kind.
	20261224013000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid=to_regclass('public.mail_outbox')
		  AND conname='mail_outbox_kind_check'
		  AND pg_get_constraintdef(oid) LIKE '%''team_meeting_changed''%'
		  AND EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid=to_regclass('public.team_work_notices') AND attname='cancelled' AND NOT attisdropped)
		  AND pg_get_indexdef(to_regclass('public.team_work_notices_once_idx')) LIKE '%team_meeting_changed%'`,
	// The kind check 20261224013000 widened NOT VALID, validated.
	20261224014000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid=to_regclass('public.mail_outbox')
		  AND conname='mail_outbox_kind_check' AND convalidated
		  AND pg_get_constraintdef(oid) LIKE '%''team_meeting_changed''%'`,
	// Team Entrants: their limits and names, their members in a published
	// result, the hidden ones and the record's kinds.
	20261224100000: `
		SELECT 1
		WHERE to_regclass('public.competition_hidden_members') IS NOT NULL
		  AND to_regclass('public.competition_result_members_ticket_idx') IS NOT NULL
		  AND (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'competitions' AND column_name IN ('team_min', 'team_max')
		  ) = 2
		  AND EXISTS (
			SELECT 1 FROM pg_index
			WHERE indexrelid = to_regclass('public.competition_entrants_team_name_key') AND indisunique AND indisvalid
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_trigger
			WHERE NOT tgisinternal AND tgrelid = to_regclass('public.competition_result_members')
			  AND tgname = 'competition_result_members_append_only'
		  )
		  AND (
			SELECT count(*) FROM pg_constraint
			WHERE (conrelid = to_regclass('public.competitions') AND conname = 'competitions_team_size_check')
			   OR (conrelid = to_regclass('public.competition_entrants') AND conname = 'competition_entrants_team_name_check')
			   OR (conrelid = to_regclass('public.competition_audit_events') AND conname = 'competition_audit_events_kind_check'
				AND pg_get_constraintdef(oid) LIKE '%''member_joined''%')
		  ) = 3`,
	// The constraints 20261224100000 added NOT VALID, validated.
	20261224100100: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM pg_constraint
			WHERE convalidated
			  AND ((conrelid = to_regclass('public.competitions') AND conname = 'competitions_team_size_check')
				OR (conrelid = to_regclass('public.competition_entrants') AND conname = 'competition_entrants_team_name_check')
				OR (conrelid = to_regclass('public.competition_audit_events') AND conname = 'competition_audit_events_kind_check'
					AND pg_get_constraintdef(oid) LIKE '%''member_joined''%'))
		  ) = 3`,
	// The Awards, the published rows' and the lifecycle record's kinds.
	20261224200000: `
		SELECT 1
		WHERE to_regclass('public.competition_awards') IS NOT NULL
		  AND to_regclass('public.competition_award_recipients') IS NOT NULL
		  AND to_regclass('public.competition_awards_competition_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'competition_result_rows' AND column_name = 'awards'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.competition_result_rows') AND conname = 'competition_result_rows_awards_check'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.competition_audit_events') AND conname = 'competition_audit_events_kind_check'
			  AND pg_get_constraintdef(oid) LIKE '%award_taken%'
		  )`,
	// The checks 20261224200000 added NOT VALID, validated.
	20261224200100: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM pg_constraint
			WHERE convalidated
			  AND ((conrelid = to_regclass('public.competition_result_rows') AND conname = 'competition_result_rows_awards_check')
				OR (conrelid = to_regclass('public.competition_audit_events') AND conname = 'competition_audit_events_kind_check'
					AND pg_get_constraintdef(oid) LIKE '%award_taken%'))
		  ) = 2`,
	// Items of a Stage and the verdicts on them: the table, the ledger's two
	// columns with their constraints, and the live score index that leaves
	// verdicts out.
	20261224400000: `
		SELECT 1
		WHERE to_regclass('public.competition_items') IS NOT NULL
		  AND to_regclass('public.competition_items_stage_idx') IS NOT NULL
		  AND to_regclass('public.competition_items_live_key_idx') IS NOT NULL
		  AND (
			SELECT count(*) FROM pg_constraint
			WHERE conrelid = to_regclass('public.competition_submissions')
			  AND conname IN ('competition_submissions_verdict_check', 'competition_submissions_item_id_fkey',
				'competition_submissions_verdict_has_item', 'competition_submissions_manual_says')
		  ) = 4
		  AND pg_get_indexdef(to_regclass('public.competition_submissions_live_manual_idx')) LIKE '%item_id IS NULL%'`,
	// The constraints 20261224400000 added NOT VALID, validated.
	20261224400100: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM pg_constraint
			WHERE convalidated AND conrelid = to_regclass('public.competition_submissions')
			  AND conname IN ('competition_submissions_item_id_fkey', 'competition_submissions_verdict_has_item',
				'competition_submissions_manual_says')
		  ) = 3`,
	// What a rejected submission got from each subtask: the ledger's column
	// and its rule.
	20261224400200: `
		SELECT 1
		FROM pg_constraint
		WHERE conrelid = to_regclass('public.competition_submissions')
		  AND conname = 'competition_submissions_subtasks_check'`,
	// The constraint 20261224400200 added NOT VALID, validated.
	20261224400300: `
		SELECT 1
		FROM pg_constraint
		WHERE convalidated AND conrelid = to_regclass('public.competition_submissions')
		  AND conname = 'competition_submissions_subtasks_check'`,
	// A Competition's staff, one live row per person, and the guards of the
	// row's three account links.
	20261224500000: `
		SELECT 1
		WHERE to_regclass('public.competition_staff') IS NOT NULL
		  AND to_regclass('public.competition_staff_user_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_index
			WHERE indexrelid = to_regclass('public.competition_staff_live_key') AND indisunique AND indisvalid
		  )
		  AND (
			SELECT count(*) FROM pg_trigger
			WHERE NOT tgisinternal AND tgrelid = to_regclass('public.competition_staff')
			  AND tgname IN ('competition_staff_require_active_subject', 'competition_staff_require_active_granter', 'competition_staff_require_active_revoker')
		  ) = 3`,
	// The batch a News notice was told in.
	20261224600000: `
		SELECT 1 FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'news_notices' AND column_name = 'batch_id'`,
	// "Publish and e-mail" (docs/news-workflow.md "E-mail").
	20261224610000: `
		SELECT 1
		WHERE to_regclass('public.news_mail_outbox_audience_key') IS NOT NULL
		  AND to_regclass('public.news_mail_outbox_due_idx') IS NOT NULL
		  AND to_regclass('public.news_mail_outbox_check_idx') IS NOT NULL
		  AND (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'news_versions' AND column_name IN ('leader_email', 'email_due')
		  ) = 2
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.news_notices') AND conname = 'news_notices_kind_check'
			  AND pg_get_constraintdef(oid) LIKE '%mail_failed%'
		  )`,
	20261224611000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.news_notices') AND conname = 'news_notices_kind_check' AND convalidated
		  AND pg_get_constraintdef(oid) LIKE '%mail_failed%'`,
	// The Award certificates' columns, keys and checks, and the club's
	// template.
	20261224700000: `
		SELECT 1
		WHERE to_regclass('public.competition_certificates') IS NOT NULL
		  AND to_regclass('public.certificates_event_ticket_participation_key') IS NOT NULL
		  AND to_regclass('public.certificates_award_ticket_key') IS NOT NULL
		  AND to_regclass('public.certificates_competition_idx') IS NOT NULL
		  AND to_regclass('public.certificate_batches_competition_idx') IS NOT NULL
		  AND to_regclass('public.certificates_event_ticket_active_idx') IS NULL
		  AND (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'certificates'
			  AND column_name IN ('kind', 'competition_id', 'competition_result_id', 'award_id', 'award_title',
				'award_rank', 'competition_name', 'team_name', 'superseded_by_result_id')
		  ) = 9
		  AND (
			SELECT count(*) FROM pg_constraint
			WHERE (conrelid = to_regclass('public.certificates') AND conname IN ('certificates_award_check',
					'certificates_competition_award_fkey', 'certificates_competition_result_fkey'))
			   OR (conrelid = to_regclass('public.certificate_batches') AND conname IN ('certificate_batches_award_check',
					'certificate_batches_competition_award_fkey', 'certificate_batches_competition_result_fkey'))
			   OR (conname IN ('certificate_batches_reason_check', 'certificate_batches_template_source_check',
					'certificate_template_bindings_scope_check') AND pg_get_constraintdef(oid) LIKE '%''award''%')
		  ) = 9`,
	// The checks and keys 20261224700000 added NOT VALID, validated.
	20261224700100: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM pg_constraint
			WHERE convalidated
			  AND ((conrelid = to_regclass('public.certificates') AND conname IN ('certificates_award_check',
					'certificates_competition_award_fkey', 'certificates_competition_result_fkey'))
				OR (conrelid = to_regclass('public.certificate_batches') AND conname IN ('certificate_batches_award_check',
					'certificate_batches_competition_award_fkey', 'certificate_batches_competition_result_fkey'))
				OR (conname IN ('certificate_batches_reason_check', 'certificate_batches_template_source_check',
					'certificate_template_bindings_scope_check') AND pg_get_constraintdef(oid) LIKE '%''award''%'))
		  ) = 9`,
	// The names hidden in a whole Series and the record's kind for one shown
	// again.
	20261224750000: `
		SELECT 1
		WHERE to_regclass('public.competition_entrants_hidden_in_series_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'competition_entrants' AND column_name = 'name_hidden_in_series' AND is_nullable = 'NO'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.competition_audit_events') AND conname = 'competition_audit_events_kind_check'
			  AND pg_get_constraintdef(oid) LIKE '%''name_shown''%'
		  )`,
	// The kind check 20261224750000 widened NOT VALID, validated.
	20261224750100: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.competition_audit_events') AND conname = 'competition_audit_events_kind_check'
		  AND convalidated AND pg_get_constraintdef(oid) LIKE '%''name_shown''%'`,
	// The names hidden in a whole Series, by Ticket.
	20261224760000: `SELECT 1 WHERE to_regclass('public.competition_series_hidden_tickets') IS NOT NULL`,
	// The imports of external results, the ledger's two columns with their
	// constraints, and the live score index that covers imported totals.
	20261224770000: `
		SELECT 1
		WHERE to_regclass('public.competition_imports') IS NOT NULL
		  AND to_regclass('public.competition_imports_request_key') IS NOT NULL
		  AND to_regclass('public.competition_submissions_import_idx') IS NOT NULL
		  AND (
			SELECT count(*) FROM pg_trigger
			WHERE NOT tgisinternal AND tgrelid = to_regclass('public.competition_imports')
			  AND tgname IN ('competition_imports_append_only', 'competition_imports_require_active_recorder', 'competition_imports_require_active_revoker')
		  ) = 3
		  AND (
			SELECT count(*) FROM pg_constraint
			WHERE conrelid = to_regclass('public.competition_submissions')
			  AND conname IN ('competition_submissions_import_id_fkey', 'competition_submissions_import_check',
				'competition_submissions_external_rank_check')
		  ) = 3
		  AND pg_get_indexdef(to_regclass('public.competition_submissions_live_manual_idx')) LIKE '%native%'`,
	// The constraints 20261224770000 added NOT VALID, validated.
	20261224770100: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM pg_constraint
			WHERE convalidated AND conrelid = to_regclass('public.competition_submissions')
			  AND conname IN ('competition_submissions_import_id_fkey', 'competition_submissions_import_check',
				'competition_submissions_external_rank_check')
		  ) = 3`,
	// The lifecycle record's kinds of an import and an export.
	20261224770200: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.competition_audit_events') AND conname = 'competition_audit_events_kind_check'
		  AND pg_get_constraintdef(oid) LIKE '%''emails_exported''%'`,
	// The kind check 20261224770200 widened NOT VALID, validated.
	20261224770300: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.competition_audit_events') AND conname = 'competition_audit_events_kind_check'
		  AND convalidated AND pg_get_constraintdef(oid) LIKE '%''emails_exported''%'`,
	// The other Teams' sites a News version asks for.
	20261224780000: `
		SELECT 1
		WHERE to_regclass('public.news_surface_requests') IS NOT NULL
		  AND to_regclass('public.news_surface_requests_news_idx') IS NOT NULL
		  AND to_regclass('public.news_surface_requests_surface_idx') IS NOT NULL`,
	// The News pinned on a Team's site.
	20261224780100: `
		SELECT 1
		WHERE to_regclass('public.news_surface_pins') IS NOT NULL
		  AND to_regclass('public.news_surface_pins_news_idx') IS NOT NULL`,
	// Who sees a Stage's table, when it freezes, when a Competition was closed
	// and how a Stage was scored before.
	20261224790000: `
		SELECT 1
		WHERE to_regclass('public.competition_stage_past_settings') IS NOT NULL
		  AND to_regclass('public.competition_stage_past_settings_stage_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'competitions' AND column_name = 'closed_at'
		  )
		  AND (
			SELECT count(*) FROM pg_constraint
			WHERE conrelid = to_regclass('public.competition_stages')
			  AND conname IN ('competition_stages_visibility_check', 'competition_stages_freeze_check')
		  ) = 2`,
	// Since when a person is told what the console did to their account.
	20261224810000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.console_audit_cursor') AND conname = 'console_audit_cursor_accounts_since_check'`,
	// Whether anybody but a News version's maker wrote its text.
	20261224900000: `
		SELECT 1 FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'news_versions' AND column_name = 'others_wrote'
		  AND EXISTS (
			SELECT 1 FROM pg_trigger
			WHERE NOT tgisinternal AND tgrelid = to_regclass('public.news_versions') AND tgname = 'news_versions_note_other_writer'
		  )`,
	// The mail_outbox kind of a published result (docs/competitions.md
	// "Telling the competitors").
	20261224910000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid=to_regclass('public.mail_outbox')
		  AND conname='mail_outbox_kind_check'
		  AND pg_get_constraintdef(oid) LIKE '%''competition_result_published''%'`,
	// The kind check 20261224910000 widened NOT VALID, validated.
	20261224911000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid=to_regclass('public.mail_outbox')
		  AND conname='mail_outbox_kind_check' AND convalidated
		  AND pg_get_constraintdef(oid) LIKE '%''competition_result_published''%'`,
	// The yearly club membership: the Seasons' settings with their
	// constraints and guard, the memberships, their keys and triggers.
	20261224920000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'seasons'
			  AND column_name IN ('membership_starts_on', 'membership_ends_on', 'membership_fee_kurus',
				'membership_payment_note', 'membership_updated_by', 'membership_updated_at')
		  ) = 6
		  AND (
			SELECT count(*) FROM pg_constraint
			WHERE conrelid = to_regclass('public.seasons')
			  AND conname IN ('seasons_membership_check', 'seasons_membership_updated_by_fkey', 'seasons_membership_year_excl')
		  ) = 3
		  AND to_regclass('public.club_memberships_season_idx') IS NOT NULL
		  AND to_regclass('public.club_memberships_user_idx') IS NOT NULL
		  AND (
			SELECT count(*) FROM pg_index
			WHERE indisunique AND indisvalid
			  AND indexrelid IN (to_regclass('public.club_memberships_season_user_key'),
				to_regclass('public.club_memberships_season_email_key'), to_regclass('public.club_memberships_request_key'))
		  ) = 3
		  AND (
			SELECT count(*) FROM pg_trigger
			WHERE NOT tgisinternal
			  AND ((tgrelid = to_regclass('public.seasons') AND tgname = 'seasons_require_active_membership_updater')
				OR (tgrelid = to_regclass('public.club_memberships')
					AND tgname IN ('club_memberships_append_only', 'club_memberships_require_active_member',
						'club_memberships_require_active_receiver', 'club_memberships_require_active_recorder',
						'club_memberships_require_active_canceller')))
		  ) = 6`,
	// The constraints 20261224920000 added NOT VALID, validated.
	20261224920100: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM pg_constraint
			WHERE convalidated AND conrelid = to_regclass('public.seasons')
			  AND conname IN ('seasons_membership_check', 'seasons_membership_updated_by_fkey')
		  ) = 2`,
	// The Team audit record's club_membership.year (docs/club-membership.md),
	// whose target is neither a Group nor a person.
	20261225100000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM pg_constraint
			WHERE conrelid = to_regclass('public.team_audit_records')
			  AND conname IN ('team_audit_records_action_check', 'team_audit_records_group_id_check', 'team_audit_records_group_path_check')
			  AND pg_get_constraintdef(oid) LIKE '%''club_membership.year''%'
		  ) = 3`,
	// The three checks 20261225100000 widened NOT VALID, validated.
	20261225100100: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM pg_constraint
			WHERE convalidated AND conrelid = to_regclass('public.team_audit_records')
			  AND conname IN ('team_audit_records_action_check', 'team_audit_records_group_id_check', 'team_audit_records_group_path_check')
			  AND pg_get_constraintdef(oid) LIKE '%''club_membership.year''%'
		  ) = 3`,
	// The mail_outbox kinds of a club membership (docs/club-membership.md
	// "Mails").
	20261225110000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid=to_regclass('public.mail_outbox')
		  AND conname='mail_outbox_kind_check'
		  AND pg_get_constraintdef(oid) LIKE '%''club_membership_cancelled''%'`,
	// The kind check 20261225110000 widened NOT VALID, validated.
	20261225110100: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid=to_regclass('public.mail_outbox')
		  AND conname='mail_outbox_kind_check' AND convalidated
		  AND pg_get_constraintdef(oid) LIKE '%''club_membership_cancelled''%'`,
	// Several Stages in a Competition: the advancements with their Entrants and
	// triggers, the Stages' weight and archiving, the composite rule and the
	// lifecycle record's kinds.
	20261225200000: `
		SELECT 1
		WHERE to_regclass('public.competition_advancements_live_key') IS NOT NULL
		  AND to_regclass('public.competition_advancements_live_target_key') IS NOT NULL
		  AND (
			SELECT count(*) FROM pg_trigger
			WHERE NOT tgisinternal AND (
				tgrelid = to_regclass('public.competition_advancements') AND tgname IN ('competition_advancements_append_only',
					'competition_advancements_require_active_recorder', 'competition_advancements_require_active_revoker')
				OR tgrelid = to_regclass('public.competition_advancement_entrants') AND tgname = 'competition_advancement_entrants_append_only')
		  ) = 4
		  AND (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND (table_name, column_name) IN (('competitions', 'composite'),
				('competition_stages', 'weight'), ('competition_stages', 'archived_at'), ('competition_results', 'composite'))
		  ) = 4
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.competition_audit_events') AND conname = 'competition_audit_events_kind_check'
			  AND pg_get_constraintdef(oid) LIKE '%''stage_advanced''%'
		  )`,
	// The kind check 20261225200000 widened NOT VALID, validated.
	20261225200100: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.competition_audit_events') AND conname = 'competition_audit_events_kind_check'
		  AND convalidated AND pg_get_constraintdef(oid) LIKE '%''stage_advanced''%'`,
	// What came of a News's e-mails.
	20261225300000: `
		SELECT 1 WHERE to_regclass('public.news_mail_totals') IS NOT NULL`,
	// A News's short links and their clicks by day.
	20261225310000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.urls') AND conname = 'urls_page_news_id_fkey'
		  AND to_regclass('public.urls_page_news_idx') IS NOT NULL AND to_regclass('public.urls_current_news_idx') IS NOT NULL
		  AND to_regclass('public.news_click_days') IS NOT NULL`,
	// The links made before, bound to their News, and their clicks.
	20261225310100: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.urls') AND conname = 'urls_page_news_id_fkey' AND convalidated`,
	// What Entrants hand in for a Stage (docs/competition-submissions.md):
	// the three tables, the guards of their account links, the triggers that
	// write the files' Media attachments, and the role tables that know
	// their role.
	20261226100000: `
		SELECT 1
		WHERE to_regclass('public.competition_submission_settings') IS NOT NULL
		  AND to_regclass('public.competition_submission_versions') IS NOT NULL
		  AND to_regclass('public.competition_submission_files') IS NOT NULL
		  AND to_regclass('public.competition_submission_files_media_idx') IS NOT NULL
		  AND (
			SELECT count(*) FROM pg_trigger
			WHERE NOT tgisinternal AND (
				tgrelid = to_regclass('public.competition_submission_settings') AND tgname = 'competition_submission_settings_require_active_editor'
				OR tgrelid = to_regclass('public.competition_submission_versions') AND tgname IN (
					'competition_submission_versions_require_active_submitter', 'competition_submission_versions_require_active_decider'))
		  ) = 3
		  AND (
			SELECT count(*) FROM (VALUES
				('competition_submission_files_attachments_insert', 4),
				('competition_submission_files_attachments_update', 16),
				('competition_submission_files_attachments_delete', 8)
			) expected(trigger_name, trigger_type)
			JOIN pg_trigger actual
			  ON actual.tgrelid = to_regclass('public.competition_submission_files')
			 AND actual.tgname = expected.trigger_name
			 AND actual.tgtype = expected.trigger_type
			 AND actual.tgenabled = 'O'
			 AND NOT actual.tgisinternal
			 AND actual.tgfoid = to_regprocedure('public.sync_core_media_attachments()')
			 AND strpos(encode(actual.tgargs, 'escape'), 'competition_submission') > 0
		  ) = 3
		  AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_role_purposes'
			  AND prosrc LIKE '%(''core'', ''competition_submission'', ''competition_submission'')%'
		  )
		  AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_roles_without_legacy'
			  AND prosrc LIKE '%(''core'', ''competition_submission'')%'
		  )`,
	// The lifecycle record's kinds of an organizer's submission and decision,
	// NOT VALID in the first and validated in the second.
	20261226110000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.competition_audit_events') AND conname = 'competition_audit_events_kind_check'
		  AND pg_get_constraintdef(oid) LIKE '%''submission_status''%''submission_sent''%'`,
	20261226110100: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.competition_audit_events') AND conname = 'competition_audit_events_kind_check'
		  AND convalidated AND pg_get_constraintdef(oid) LIKE '%''submission_status''%''submission_sent''%'`,
	// And of a submission emptied on request.
	20261226130000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.competition_audit_events') AND conname = 'competition_audit_events_kind_check'
		  AND pg_get_constraintdef(oid) LIKE '%''submission_removed''%'`,
	20261226130100: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.competition_audit_events') AND conname = 'competition_audit_events_kind_check'
		  AND convalidated AND pg_get_constraintdef(oid) LIKE '%''submission_removed''%'`,
	// The mail that asks last year's members to renew
	// (docs/club-membership.md "The renewal mail").
	20261226200000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'seasons'
			  AND column_name IN ('membership_renewal_sent_at', 'membership_renewal_sent_count', 'membership_renewal_request_hash')
		  ) = 3
		  AND (
			SELECT count(*) FROM pg_constraint
			WHERE conrelid = to_regclass('public.mail_outbox') AND conname = 'mail_outbox_kind_check'
			  AND pg_get_constraintdef(oid) LIKE '%''club_membership_renewal''%'
			  OR conrelid = to_regclass('public.team_audit_records')
			  AND conname IN ('team_audit_records_action_check', 'team_audit_records_group_id_check', 'team_audit_records_group_path_check')
			  AND pg_get_constraintdef(oid) LIKE '%''club_membership.renewal_mail''%'
		  ) = 4`,
	// The checks 20261226200000 widened NOT VALID, validated.
	20261226200100: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM pg_constraint
			WHERE convalidated AND (
				conrelid = to_regclass('public.mail_outbox') AND conname = 'mail_outbox_kind_check'
				AND pg_get_constraintdef(oid) LIKE '%''club_membership_renewal''%'
				OR conrelid = to_regclass('public.team_audit_records')
				AND conname IN ('team_audit_records_action_check', 'team_audit_records_group_id_check', 'team_audit_records_group_path_check')
				AND pg_get_constraintdef(oid) LIKE '%''club_membership.renewal_mail''%')
		  ) = 4`,
	// Who judges a Competition and the scores they give
	// (docs/competition-judging.md): the three tables, the guards of their
	// account links and what keeps the scores and recusals.
	20261226300000: `
		SELECT 1
		WHERE to_regclass('public.competition_judges') IS NOT NULL
		  AND to_regclass('public.competition_judge_scores') IS NOT NULL
		  AND to_regclass('public.competition_judge_recusals') IS NOT NULL
		  AND to_regclass('public.competition_judges_user_idx') IS NOT NULL
		  AND to_regclass('public.competition_judge_scores_live_key') IS NOT NULL
		  AND to_regclass('public.competition_judge_scores_judge_idx') IS NOT NULL
		  AND (
			SELECT count(*) FROM pg_trigger
			WHERE NOT tgisinternal AND (
				tgrelid = to_regclass('public.competition_judges') AND tgname IN (
					'competition_judges_require_active_subject', 'competition_judges_require_active_assigner', 'competition_judges_require_active_revoker', 'competition_judges_require_active_excluder')
				OR tgrelid = to_regclass('public.competition_judge_scores') AND tgname = 'competition_judge_scores_append_only'
				OR tgrelid = to_regclass('public.competition_judge_recusals') AND tgname = 'competition_judge_recusals_append_only')
		  ) = 6`,
	// The lifecycle record's kinds and basis of the judging, NOT VALID in the
	// first and validated in the second.
	20261226310000: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM pg_constraint
			WHERE conrelid = to_regclass('public.competition_audit_events') AND (
				conname = 'competition_audit_events_kind_check' AND pg_get_constraintdef(oid) LIKE '%''judge_assigned''%''judge_scores_restored''%'
				OR conname = 'competition_audit_events_actor_basis_check' AND pg_get_constraintdef(oid) LIKE '%''judge''%')
		) = 2`,
	20261226310100: `
		SELECT 1
		WHERE (
			SELECT count(*) FROM pg_constraint
			WHERE conrelid = to_regclass('public.competition_audit_events') AND convalidated AND (
				conname = 'competition_audit_events_kind_check' AND pg_get_constraintdef(oid) LIKE '%''judge_assigned''%''judge_scores_restored''%'
				OR conname = 'competition_audit_events_actor_basis_check' AND pg_get_constraintdef(oid) LIKE '%''judge''%')
		) = 2`,
	// One raffle per drawer and Idempotency-Key of an Event.
	20261226320000: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.event_raffles') AND convalidated
			  AND conname = 'event_raffles_request_hash_check')
		  AND EXISTS (
			SELECT 1 FROM pg_index
			WHERE indexrelid = to_regclass('public.event_raffles_request_key') AND indisunique AND indisvalid
			  AND pg_get_indexdef(indexrelid) LIKE '%(event_id, drawn_by, request_hash) WHERE (request_hash IS NOT NULL)')`,
	// The record of one certificate's resends and its two indexes.
	20261226330000: `
		SELECT 1
		WHERE to_regclass('public.certificate_mail_resends') IS NOT NULL
		  AND to_regclass('public.certificate_mail_resends_recent_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_index
			WHERE indexrelid = to_regclass('public.certificate_mail_resends_request_key') AND indisunique AND indisvalid)`,
	// The Apple Wallet passes: the table, one pass a person, and the account
	// reference guard.
	20261228120000: `
		SELECT 1
		WHERE to_regclass('public.skypass_apple_wallet_passes') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_index
			WHERE indexrelid = to_regclass('public.skypass_apple_wallet_passes_user_key') AND indisunique AND indisvalid)
		  AND EXISTS (
			SELECT 1 FROM pg_trigger
			WHERE tgrelid = to_regclass('public.skypass_apple_wallet_passes')
			  AND tgname = 'skypass_apple_wallet_passes_require_active_subject')`,
	// The teams competitors open themselves (docs/competition-team-signup.md):
	// the mark on the team, its invitation code's digest and the lifecycle
	// record's basis, NOT VALID in the first and validated in the second.
	20261228200000: `
		SELECT 1
		WHERE to_regclass('public.competition_team_invites') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'competition_entrants'
			  AND column_name = 'opened_by_member' AND is_nullable = 'NO')
		  AND EXISTS (
			SELECT 1 FROM pg_index
			WHERE indexrelid = to_regclass('public.competition_team_invites_code_key') AND indisunique AND indisvalid)
		  AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.competition_audit_events')
			  AND conname = 'competition_audit_events_actor_basis_check' AND pg_get_constraintdef(oid) LIKE '%''entrant''%')`,
	20261228200100: `
		SELECT 1
		WHERE EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass('public.competition_audit_events') AND convalidated
			  AND conname = 'competition_audit_events_actor_basis_check' AND pg_get_constraintdef(oid) LIKE '%''entrant''%')`,
	// Files of predictions and the answer keys (docs/competition-predictions.md):
	// both tables, a file's one row, and both Media roles.
	20261228210000: `
		SELECT 1
		WHERE to_regclass('public.competition_metric_keys') IS NOT NULL
		  AND to_regclass('public.competition_predictions') IS NOT NULL
		  AND to_regclass('public.competition_predictions_entrant_idx') IS NOT NULL
		  AND to_regclass('public.competition_predictions_submitter_idx') IS NOT NULL
		  AND to_regclass('public.competition_predictions_queue_idx') IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM pg_index
			WHERE indexrelid = to_regclass('public.competition_predictions_media_key') AND indisunique AND indisvalid)
		  AND EXISTS (
			SELECT 1 FROM pg_trigger
			WHERE tgrelid = to_regclass('public.competition_predictions') AND NOT tgisinternal
			  AND tgname = 'competition_predictions_require_active_submitter')
		  AND (
			SELECT count(*) FROM (VALUES
				('competition_metric_keys', 'competition_answer_key'),
				('competition_predictions', 'competition_prediction')
			) owner(table_name, role)
			CROSS JOIN (VALUES ('_attachments_insert', 4), ('_attachments_update', 16), ('_attachments_delete', 8)) expected(suffix, trigger_type)
			JOIN pg_trigger actual
			  ON actual.tgrelid = to_regclass('public.' || owner.table_name)
			 AND actual.tgname = owner.table_name || expected.suffix
			 AND actual.tgtype = expected.trigger_type
			 AND actual.tgenabled = 'O'
			 AND NOT actual.tgisinternal
			 AND actual.tgfoid = to_regprocedure('public.sync_core_media_attachments()')
			 AND strpos(encode(actual.tgargs, 'escape'), owner.role) > 0
		  ) = 6
		  AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_role_purposes'
			  AND prosrc LIKE '%(''core'', ''competition_answer_key'', ''competition_answer_key'')%'
			  AND prosrc LIKE '%(''core'', ''competition_prediction'', ''competition_prediction'')%')
		  AND EXISTS (
			SELECT 1 FROM pg_proc
			WHERE proname = 'media_roles_without_legacy'
			  AND prosrc LIKE '%(''core'', ''competition_answer_key'')%'
			  AND prosrc LIKE '%(''core'', ''competition_prediction'')%')`,
	// The flags of a task and what was tried (docs/competition-flags.md): every
	// table, its rules, and what the reads need.
	20261228220000: `
		SELECT 1
		WHERE to_regclass('public.competition_item_hints_item_idx') IS NOT NULL
		  AND to_regclass('public.competition_hint_openings_entrant_idx') IS NOT NULL
		  AND to_regclass('public.competition_flag_attempts_entrant_idx') IS NOT NULL
		  AND (
			SELECT count(*) FROM pg_constraint
			WHERE convalidated AND (conrelid, conname) IN (
				(to_regclass('public.competition_item_secrets'), 'competition_item_secrets_secret_check'),
				(to_regclass('public.competition_item_secrets'), 'competition_item_secrets_position_key'),
				(to_regclass('public.competition_item_hints'), 'competition_item_hints_body_check'),
				(to_regclass('public.competition_hint_openings'), 'competition_hint_openings_pkey'),
				(to_regclass('public.competition_flag_attempts'), 'competition_flag_attempts_entrant_fkey'),
				(to_regclass('public.competition_flag_counts'), 'competition_flag_counts_pkey'))
		  ) = 6`,
	// The phone's switches beyond the Events (docs/communication-preferences.md
	// "Phone notifications"), and their check validated.
	20261229100000: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.communication_preferences') AND conname = 'communication_preferences_category_check'
		  AND pg_get_constraintdef(oid) LIKE '%''account''%'`,
	20261229100100: `
		SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('public.communication_preferences') AND conname = 'communication_preferences_category_check'
		  AND convalidated AND pg_get_constraintdef(oid) LIKE '%''account''%'`,
	// A User and a guest's Tickets by e-mail, and an Event's certificate jobs.
	20261231200000: `
		SELECT 1 FROM pg_index
		WHERE indexrelid = to_regclass('public.users_email_idx') AND indrelid = to_regclass('public.users')
		  AND indisvalid AND pg_get_indexdef(indexrelid) LIKE '%(lower(email))'`,
	20261231200100: `
		SELECT 1 FROM pg_index
		WHERE indexrelid = to_regclass('public.users_school_email_idx') AND indrelid = to_regclass('public.users')
		  AND indisvalid AND pg_get_indexdef(indexrelid) LIKE '%(lower(school_email)) WHERE (school_email <> ''''::text)'`,
	20261231200200: `
		SELECT 1 FROM pg_index
		WHERE indexrelid = to_regclass('public.tickets_guest_email_idx') AND indrelid = to_regclass('public.tickets')
		  AND indisvalid AND pg_get_indexdef(indexrelid) LIKE '%(lower(guest_email)) WHERE (guest_email <> ''''::text)'`,
	20261231200300: `
		SELECT 1 FROM pg_index
		WHERE indexrelid = to_regclass('public.certificate_jobs_event_idx') AND indrelid = to_regclass('public.certificate_jobs')
		  AND indisvalid AND pg_get_indexdef(indexrelid) LIKE '%(event_id, ticket_id)'`,
}

// concurrentIndexes are the migrations that build one index with CREATE
// INDEX CONCURRENTLY, by the index's name. Such a statement cannot run in a
// transaction, so each of their files is that one statement (a single
// statement of the simple protocol runs outside a transaction block). A
// build that stopped midway leaves an invalid index that IF NOT EXISTS
// would keep; Apply drops it, concurrently too, before the build runs again.
var concurrentIndexes = map[int64]string{
	20261005140000: "url_hits_personal_at_idx",
	20261007120000: "url_hits_personal_at_v3_idx",
	20261223172000: "attendance_mails_summary_key",
	20261231200000: "users_email_idx",
	20261231200100: "users_school_email_idx",
	20261231200200: "tickets_guest_email_idx",
	20261231200300: "certificate_jobs_event_idx",
}

// LockName names the advisory lock Apply holds while it migrates. Advisory
// locks belong to the database, not to the login, so the replicas of a
// release and the two rotating logins of core's role all wait on the same
// one.
const LockName = "core-backend migrations"

// Apply brings the schema up to date. It runs on one connection that holds
// the session advisory lock LockName from before it reads schema_migrations
// until it ends, so replicas starting at the same time migrate one after the
// other: the first applies, the next waits and then finds every version
// recorded. Nothing else changes on the session (no SET ROLE, no RESET):
// the migrations run as the login's own session role, as before. The
// connection leaves the pool and is closed at the end, which releases the
// lock whatever happened in between.
func Apply(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := ApplyReport(ctx, pool)
	return err
}

// Report is where Apply left the database: the newest version recorded
// before (From) and after (To; 0 for none), the newest migration the build
// embeds (Latest), the versions it ran (Applied) and those it found already
// in the schema and only recorded (Recorded), both empty when there were
// none. Ahead: the database holds a version newer than the build (the
// previous image after a rollback); nothing of it is undone.
type Report struct {
	From     int64
	To       int64
	Latest   int64
	Applied  []int64
	Recorded []int64
	Ahead    bool
}

// ApplyReport is Apply, saying what it did (the migrate command's report).
// Applied and Recorded are those of this run, read under the lock. ctx
// ends the wait for the lock; once it holds the lock the migrations are not
// cut off by it (a stop signal never leaves one half done).
func ApplyReport(ctx context.Context, pool *pgxpool.Pool) (Report, error) {
	held, err := pool.Acquire(ctx)
	if err != nil {
		return Report{}, fmt.Errorf("migrate: connection: %w", err)
	}
	conn := held.Hijack()
	defer conn.Close(context.Background())
	if err := lock(ctx, conn); err != nil {
		return Report{}, err
	}
	return apply(context.WithoutCancel(ctx), conn)
}

// Mode is DATABASE_MIGRATIONS_MODE: whether the server applies the
// migrations at start-up.
type Mode string

const (
	// ModeApply migrates before listening (the default, as before).
	ModeApply Mode = "apply"
	// ModeOff starts without touching the schema: the migration job
	// (`core-backend migrate`) owns it.
	ModeOff Mode = "off"
)

// ModeEnv names the variable ModeFromEnv reads.
const ModeEnv = "DATABASE_MIGRATIONS_MODE"

// ModeFromEnv reads DATABASE_MIGRATIONS_MODE: apply (also when unset) or
// off. Anything else stops start-up.
func ModeFromEnv(getenv func(string) string) (Mode, error) {
	switch mode := Mode(strings.TrimSpace(getenv(ModeEnv))); mode {
	case "", ModeApply:
		return ModeApply, nil
	case ModeOff:
		return ModeOff, nil
	default:
		return "", fmt.Errorf("%s must be apply or off", ModeEnv)
	}
}

// OnStartup is the server's step before it listens: with ModeApply it runs
// Apply; with ModeOff it takes no connection and changes nothing.
func OnStartup(ctx context.Context, mode Mode, pool *pgxpool.Pool) (ran bool, err error) {
	if mode != ModeApply {
		return false, nil
	}
	return true, Apply(ctx, pool)
}

// DatabaseURLFromEnv is the address the migrate command connects with:
// DATABASE_MIGRATIONS_URL (the role that owns the schema; only the
// migration job has it) when set, else DATABASE_URL.
func DatabaseURLFromEnv(getenv func(string) string) string {
	if url := strings.TrimSpace(getenv("DATABASE_MIGRATIONS_URL")); url != "" {
		return url
	}
	return strings.TrimSpace(getenv("DATABASE_URL"))
}

// lockRetry is how often a replica that found LockName taken tries again.
const lockRetry = 500 * time.Millisecond

// lock takes LockName, waiting for another replica's migrations when it is
// taken. It waits by trying again (pg_try_advisory_lock), never inside
// pg_advisory_lock: a session blocked there is a transaction still open,
// and a CREATE INDEX CONCURRENTLY of the replica holding the lock waits for
// every open transaction to end, so the two would wait on each other
// (deadlock detected, SQLSTATE 40P01; TestTwoReplicasApplyAtOnce).
func lock(ctx context.Context, conn *pgx.Conn) error {
	waiting := false
	for {
		var got bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, LockName).Scan(&got); err != nil {
			return fmt.Errorf("migrate: lock: %w", err)
		}
		if got {
			return nil
		}
		if !waiting {
			log.Printf("migrate: waiting for another replica's migrations")
			waiting = true
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("migrate: lock: %w", ctx.Err())
		case <-time.After(lockRetry):
		}
	}
}

func apply(ctx context.Context, conn *pgx.Conn) (Report, error) {
	return applyBefore(ctx, conn, 0)
}

// applyBefore is apply with the migrations of version before and later left
// out, as a release that does not have them yet runs it; 0 leaves none out.
// The tests start an older image with it (the SkyNotify rename's rollback).
func applyBefore(ctx context.Context, conn *pgx.Conn, before int64) (Report, error) {
	report := Report{Applied: []int64{}, Recorded: []int64{}}
	if _, err := conn.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version BIGINT PRIMARY KEY,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`); err != nil {
		return report, fmt.Errorf("schema_migrations: %w", err)
	}

	files, err := listUp()
	if err != nil {
		return report, err
	}
	if before > 0 {
		files = slices.DeleteFunc(files, func(f file) bool { return f.version >= before })
	}
	if len(files) > 0 {
		report.Latest = files[len(files)-1].version
	}
	applied, err := loadApplied(ctx, conn)
	if err != nil {
		return report, err
	}
	for v := range applied {
		report.From = max(report.From, v)
	}
	report.To = report.From

	for _, f := range files {
		if applied[f.version] {
			continue
		}
		present, err := alreadyPresent(ctx, conn, f.version)
		if err != nil {
			return report, fmt.Errorf("fingerprint %d: %w", f.version, err)
		}
		if present {
			if err := record(ctx, conn, f.version); err != nil {
				return report, err
			}
			report.Recorded = append(report.Recorded, f.version)
			report.To = max(report.To, f.version)
			log.Printf("migrate: recorded existing %d", f.version)
			continue
		}
		body, err := fs.ReadFile(db.UpSQL, path.Join("migrations", f.name))
		if err != nil {
			return report, err
		}
		if index, ok := concurrentIndexes[f.version]; ok {
			if err := dropInvalidIndex(ctx, conn, index); err != nil {
				return report, fmt.Errorf("migration %d: %w", f.version, err)
			}
		}
		if err := execSQL(ctx, conn, string(body)); err != nil {
			return report, fmt.Errorf("migration %d: %w", f.version, err)
		}
		if _, hasFingerprint := fingerprints[f.version]; hasFingerprint {
			present, err := alreadyPresent(ctx, conn, f.version)
			if err != nil {
				return report, fmt.Errorf("migration %d postcondition: %w", f.version, err)
			}
			if !present {
				return report, fmt.Errorf("migration %d postcondition: schema fingerprint is incomplete", f.version)
			}
		}
		if err := record(ctx, conn, f.version); err != nil {
			return report, err
		}
		report.Applied = append(report.Applied, f.version)
		report.To = max(report.To, f.version)
		log.Printf("migrate: applied %d", f.version)
	}
	report.Ahead = report.To > report.Latest
	return report, nil
}

func Versions() ([]int64, error) {
	files, err := listUp()
	if err != nil {
		return nil, err
	}
	out := make([]int64, len(files))
	for i, f := range files {
		out[i] = f.version
	}
	return out, nil
}

func ExtraFormSQL() (string, error) {
	body, err := fs.ReadFile(db.UpSQL, "migrations/20260918180000_event_extra_form_urls.up.sql")
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func listUp() ([]file, error) {
	return list(db.UpSQL, ".up.sql")
}

// list returns the files of fsys's migrations directory whose names end in
// suffix, by version. Two files of one version are an error that names both:
// the second would otherwise fail the first one's fingerprint (core does not
// start) or never run on a database that has the version recorded.
func list(fsys fs.FS, suffix string) ([]file, error) {
	entries, err := fs.ReadDir(fsys, "migrations")
	if err != nil {
		return nil, err
	}
	out := make([]file, 0, len(entries))
	seen := map[int64]string{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, suffix) {
			continue
		}
		v, err := strconv.ParseInt(strings.TrimSuffix(name, path.Ext(name))[:14], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("migration name %s: %w", name, err)
		}
		if other, ok := seen[v]; ok {
			return nil, fmt.Errorf("migration version %d is used twice: %s and %s", v, other, name)
		}
		seen[v] = name
		out = append(out, file{version: v, name: name})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}

func loadApplied(ctx context.Context, conn *pgx.Conn) (map[int64]bool, error) {
	rows, err := conn.Query(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out[v] = true
	}
	return out, rows.Err()
}

func alreadyPresent(ctx context.Context, conn *pgx.Conn, version int64) (bool, error) {
	q, ok := fingerprints[version]
	if !ok {
		return false, nil
	}
	var n int
	err := conn.QueryRow(ctx, q).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// dropInvalidIndex drops index when it exists and is invalid: the remains of
// a concurrent build that stopped.
func dropInvalidIndex(ctx context.Context, conn *pgx.Conn, index string) error {
	var invalid bool
	if err := conn.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM pg_index WHERE indexrelid = to_regclass('public.' || $1::text) AND NOT indisvalid)`, index).Scan(&invalid); err != nil {
		return err
	}
	if !invalid {
		return nil
	}
	log.Printf("migrate: dropping the invalid index %s a stopped build left", index)
	return execSQL(ctx, conn, `DROP INDEX CONCURRENTLY IF EXISTS public.`+pgx.Identifier{index}.Sanitize())
}

func record(ctx context.Context, conn *pgx.Conn, version int64) error {
	_, err := conn.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1) ON CONFLICT DO NOTHING`, version)
	return err
}

// execSQL runs sql, which may be several statements, with the simple
// protocol: a file of several statements runs as one implicit transaction,
// and a single CREATE INDEX CONCURRENTLY outside any.
func execSQL(ctx context.Context, conn *pgx.Conn, sql string) error {
	sql = strings.TrimSpace(sql)
	if sql == "" {
		return nil
	}
	_, err := conn.PgConn().Exec(ctx, sql).ReadAll()
	return err
}
