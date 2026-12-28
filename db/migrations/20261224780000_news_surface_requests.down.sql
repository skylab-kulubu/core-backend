SET LOCAL lock_timeout = '5s';

-- Refuses while a site was asked: without the rows a waiting version would
-- reach another Team's site without its yes, and one the site's Leader took
-- off would be published there. The release before neither reads nor writes
-- the table: a code rollback needs no down, but it would do the same. Before
-- one, look at the waiting (and declined) rows of versions in review and the
-- removed rows of approved ones, and decide those versions first
-- (docs/news-workflow.md "Another Team's site").
LOCK TABLE news_surface_requests IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM news_surface_requests) THEN
        RAISE EXCEPTION 'refusing to drop the News surface requests while they hold rows';
    END IF;
END
$$;

DROP TABLE IF EXISTS news_surface_requests;
