SET LOCAL lock_timeout = '5s';

-- Refuses while a person has a choice the earlier check does not know:
-- dropping it would turn on again what they turned off. The release before
-- runs on the wider check, so an image rollback does not need this.
LOCK TABLE communication_preferences IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM communication_preferences WHERE scope = 'account' OR (scope = 'team' AND channel = 'push')) THEN
        RAISE EXCEPTION 'refusing to drop the phone notification choices while a person has one';
    END IF;
END;
$$;

ALTER TABLE communication_preferences DROP CONSTRAINT IF EXISTS communication_preferences_category_check;
ALTER TABLE communication_preferences ADD CONSTRAINT communication_preferences_category_check CHECK (
    (scope = 'all' AND group_id IS NULL AND news_kind IS NULL)
    OR (scope = 'club' AND group_id IS NULL AND news_kind IS NOT NULL AND news_kind IN ('duyuru', 'haber') AND channel = 'email')
    OR (scope = 'team' AND group_id IS NOT NULL AND length(group_id) BETWEEN 1 AND 64
        AND news_kind IS NOT NULL AND news_kind IN ('duyuru', 'haber', 'calisma') AND channel = 'email')
    OR (scope = 'event' AND group_id IS NULL AND news_kind IS NOT NULL
        AND ((news_kind IN ('updates', 'reminders') AND channel = 'push')
            OR (news_kind = 'messages' AND channel IN ('email', 'push'))))
    OR (scope = 'tracking' AND group_id IS NULL AND news_kind IS NULL AND channel = 'email')
);
