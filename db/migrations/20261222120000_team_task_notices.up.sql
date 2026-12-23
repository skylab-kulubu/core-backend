SET LOCAL lock_timeout = '5s';

-- A team workspace's tasks tell people (docs/team-workspace.md "Task
-- notifications"): task_assigned, the assignment opened for a person, and
-- task_reviewed, their submission returned or accepted. A row's ref is the
-- assignment.
--
-- Every row there is holds the wider checks below: they are NOT VALID (no
-- scan under the ALTER's lock) and 20261222121000 validates them.
-- squawk-ignore ban-drop-constraint -- the wider kind check replaces it in the same transaction; every row there is holds it
ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized', 'problem_answered', 'problem_reported',
        'task_assigned', 'task_reviewed')) NOT VALID;

-- A person's choice of a Team's work e-mails (kind 'calisma'), beside its
-- News kinds. No row means on, so nobody is written here. The release before
-- writes none.
-- squawk-ignore ban-drop-constraint -- the wider category check replaces it in the same transaction; every row there is holds it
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
) NOT VALID;
