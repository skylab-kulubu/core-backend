SET LOCAL lock_timeout = '5s';

-- Refuses while a site was asked: without the rows a waiting version would
-- reach another Team's site without its yes, and one the site's Leader took
-- off would be published there. The release before neither reads nor writes
-- the table, so a code rollback needs no down.
LOCK TABLE news_surface_requests IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM news_surface_requests) THEN
        RAISE EXCEPTION 'refusing to drop the News surface requests while they hold rows';
    END IF;
END
$$;

DROP TABLE IF EXISTS news_surface_requests;
