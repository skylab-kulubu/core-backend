SET LOCAL lock_timeout = '5s';

-- A person's choices for the phone beyond their Events
-- (docs/communication-preferences.md "Phone notifications"):
--
--   * scope 'account' on push: 'membership' (memberships and permissions) and
--     'security' (the account's security). group_id is NULL.
--   * a Team's work ('calisma') on push too: its tasks.
--
-- No row means on, so nobody is written here. Every row there is holds the
-- wider check: it is NOT VALID (no scan under the ALTER's lock) and
-- 20261229100100 validates it. The release before passes over such rows and
-- writes none.
-- squawk-ignore ban-drop-constraint -- the wider category check replaces it in the same transaction; every row there is holds it
ALTER TABLE communication_preferences DROP CONSTRAINT IF EXISTS communication_preferences_category_check;
ALTER TABLE communication_preferences ADD CONSTRAINT communication_preferences_category_check CHECK (
    (scope = 'all' AND group_id IS NULL AND news_kind IS NULL)
    OR (scope = 'club' AND group_id IS NULL AND news_kind IS NOT NULL AND news_kind IN ('duyuru', 'haber') AND channel = 'email')
    OR (scope = 'team' AND group_id IS NOT NULL AND length(group_id) BETWEEN 1 AND 64 AND news_kind IS NOT NULL
        AND ((news_kind IN ('duyuru', 'haber') AND channel = 'email')
            OR (news_kind = 'calisma' AND channel IN ('email', 'push'))))
    OR (scope = 'event' AND group_id IS NULL AND news_kind IS NOT NULL
        AND ((news_kind IN ('updates', 'reminders') AND channel = 'push')
            OR (news_kind = 'messages' AND channel IN ('email', 'push'))))
    OR (scope = 'account' AND group_id IS NULL AND news_kind IS NOT NULL AND news_kind IN ('membership', 'security') AND channel = 'push')
    OR (scope = 'tracking' AND group_id IS NULL AND news_kind IS NULL AND channel = 'email')
) NOT VALID;
