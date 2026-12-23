SET LOCAL lock_timeout = '5s';

-- Refuses while a task notice waits (older releases cannot send this kind)
-- or a person has a choice on a Team's work e-mails: dropping it would turn
-- on again what they turned off. The release before runs on the wider checks,
-- so an image rollback does not need this.
LOCK TABLE mail_outbox, communication_preferences IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM mail_outbox WHERE kind IN ('task_assigned', 'task_reviewed') AND done_at IS NULL) THEN
        RAISE EXCEPTION 'refusing to drop pending team task notices';
    END IF;
    IF EXISTS (SELECT 1 FROM communication_preferences WHERE scope = 'team' AND news_kind = 'calisma') THEN
        RAISE EXCEPTION 'refusing to drop the team work choices while a person has one';
    END IF;
END;
$$;

DELETE FROM mail_outbox WHERE kind IN ('task_assigned', 'task_reviewed');
ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized', 'problem_answered', 'problem_reported'));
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
