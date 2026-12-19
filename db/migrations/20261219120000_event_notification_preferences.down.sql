SET LOCAL lock_timeout = '5s';

-- Refuses while a person has a choice the earlier checks do not know:
-- dropping it would turn on again what they turned off. The release before
-- runs on the wider checks, so an image rollback does not need this.
LOCK TABLE communication_preferences IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM communication_preferences WHERE channel = 'push' OR scope = 'event') THEN
        RAISE EXCEPTION 'refusing to drop the Event notification choices while a person has one';
    END IF;
END
$$;

ALTER TABLE communication_preferences DROP CONSTRAINT IF EXISTS communication_preferences_channel_check;
ALTER TABLE communication_preferences ADD CONSTRAINT communication_preferences_channel_check
    CHECK (channel IN ('email')) NOT VALID;
ALTER TABLE communication_preferences DROP CONSTRAINT IF EXISTS communication_preferences_category_check;
ALTER TABLE communication_preferences ADD CONSTRAINT communication_preferences_category_check CHECK (
    (scope = 'all' AND group_id IS NULL AND news_kind IS NULL)
    OR (scope = 'club' AND group_id IS NULL AND news_kind IS NOT NULL AND news_kind IN ('duyuru', 'haber'))
    OR (scope = 'team' AND group_id IS NOT NULL AND length(group_id) BETWEEN 1 AND 64
        AND news_kind IS NOT NULL AND news_kind IN ('duyuru', 'haber'))
    OR (scope = 'tracking' AND group_id IS NULL AND news_kind IS NULL AND channel = 'email')
) NOT VALID;
