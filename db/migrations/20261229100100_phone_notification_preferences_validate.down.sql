SET LOCAL lock_timeout = '5s';

-- As 20261229100000 left it: the same check, NOT VALID.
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
