SET LOCAL lock_timeout = '5s';

-- A person's choices for the notifications of their Events
-- (docs/communication-preferences.md "Event notifications"), in the table of
-- the News choices:
--
--   * channel 'push': a notification on the phone. scope 'all' on it turns
--     every push off; News has no push, so club and team rows stay on 'email'
--     (as the channel check alone kept them until now).
--   * scope 'event': news_kind is 'updates' or 'reminders' (push alone: their
--     mail has no switch) or 'messages' (email and push). group_id is NULL.
--
-- No row means on, so nobody is written here. Every row there is holds the
-- wider checks: they are NOT VALID (no scan under the ALTER's lock), new and
-- changed rows are checked. The release before reads the new rows and passes
-- over them, and writes none.
-- squawk-ignore ban-drop-constraint -- the wider channel check replaces it in the same transaction; every row there is holds it
ALTER TABLE communication_preferences DROP CONSTRAINT IF EXISTS communication_preferences_channel_check;
ALTER TABLE communication_preferences ADD CONSTRAINT communication_preferences_channel_check
    CHECK (channel IN ('email', 'push')) NOT VALID;
-- squawk-ignore ban-drop-constraint -- the wider category check replaces it in the same transaction; every row there is holds it
ALTER TABLE communication_preferences DROP CONSTRAINT IF EXISTS communication_preferences_category_check;
ALTER TABLE communication_preferences ADD CONSTRAINT communication_preferences_category_check CHECK (
    (scope = 'all' AND group_id IS NULL AND news_kind IS NULL)
    OR (scope = 'club' AND group_id IS NULL AND news_kind IS NOT NULL AND news_kind IN ('duyuru', 'haber') AND channel = 'email')
    OR (scope = 'team' AND group_id IS NOT NULL AND length(group_id) BETWEEN 1 AND 64
        AND news_kind IS NOT NULL AND news_kind IN ('duyuru', 'haber') AND channel = 'email')
    OR (scope = 'event' AND group_id IS NULL AND news_kind IS NOT NULL
        AND ((news_kind IN ('updates', 'reminders') AND channel = 'push')
            OR (news_kind = 'messages' AND channel IN ('email', 'push'))))
    OR (scope = 'tracking' AND group_id IS NULL AND news_kind IS NULL AND channel = 'email')
) NOT VALID;
