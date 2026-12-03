SET LOCAL lock_timeout = '5s';

-- 20261204120000's narrowing check again: the texts only. Nothing to
-- refuse: no row changes.
CREATE OR REPLACE FUNCTION news_version_narrows(v news_versions) RETURNS boolean
LANGUAGE sql STABLE AS $$
    SELECT EXISTS (SELECT 1 FROM news_versions r
        WHERE r.id = v.restricted_from_version_id AND r.news_id = v.news_id
          AND r.title = v.title AND r.summary = v.summary AND r.body = v.body AND r.links = v.links
          AND r.cta IS NOT DISTINCT FROM v.cta AND r.event_id IS NOT DISTINCT FROM v.event_id
          AND r.season_id IS NOT DISTINCT FROM v.season_id AND r.form_url IS NOT DISTINCT FROM v.form_url
          AND r.related_team_ids = v.related_team_ids AND r.tags = v.tags AND r.credits = v.credits
          AND (COALESCE(r.seo, '{}'::jsonb) - 'ogImageMediaId') = (COALESCE(v.seo, '{}'::jsonb) - 'ogImageMediaId'))
$$;
COMMENT ON FUNCTION news_version_narrows(news_versions) IS NULL;
DROP FUNCTION IF EXISTS news_jsonb_subsequence(jsonb, jsonb);
