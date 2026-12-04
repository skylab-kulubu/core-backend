SET LOCAL lock_timeout = '5s';

-- A restrictive change only narrows (docs/news-workflow.md "Guards in the
-- database", spec §7.3; sky_lab_genel .scratch/icerik-platformu ticket 10,
-- from the review of ticket 09). news_version_narrows (20261204120000)
-- kept the texts; it now also holds what the narrowing may change:
--
--   * the version it narrows went out: an approval (YK's, or a narrowing
--     of one), live or replaced (superseded), never a draft or one waiting;
--   * its Media only lose items: the gallery, the attachments and the
--     body's images those of the version narrowed with some left out, in
--     their order, each item unchanged (news.Classify's subsequence: an
--     item's text changed, or the items reordered, is not a narrowing), the
--     cover and the share image the same or none;
--   * its terms only narrow: the surfaces a part of those narrowed (its
--     content's and its approved ones), the end the same or earlier (or set
--     where there was none), the featuring the same or shorter (none once
--     the one narrowed ended), the e-mail the same or none, the publication
--     time the same.
--
-- core decides the change (news.Classify) and writes nothing else; this is
-- the database's own check, so that a mutation that skips the approval is
-- refused here too. The release before writes only such narrowings: no row
-- changes, and none is read again.
-- Whether the JSON array small is big with some items left out: each of
-- small's items equal to one of big's, in big's order.
CREATE OR REPLACE FUNCTION news_jsonb_subsequence(small jsonb, big jsonb) RETURNS boolean
LANGUAGE plpgsql IMMUTABLE AS $$
DECLARE
    i integer := 0;
    n integer;
    item jsonb;
BEGIN
    IF jsonb_typeof(small) IS DISTINCT FROM 'array' OR jsonb_typeof(big) IS DISTINCT FROM 'array' THEN
        RETURN false;
    END IF;
    n := jsonb_array_length(big);
    FOR item IN SELECT value FROM jsonb_array_elements(small) WITH ORDINALITY ORDER BY ordinality LOOP
        WHILE i < n AND (big -> i) IS DISTINCT FROM item LOOP
            i := i + 1;
        END LOOP;
        IF i >= n THEN
            RETURN false;
        END IF;
        i := i + 1;
    END LOOP;
    RETURN true;
END;
$$;

CREATE OR REPLACE FUNCTION news_version_narrows(v news_versions) RETURNS boolean
LANGUAGE sql STABLE AS $$
    SELECT EXISTS (SELECT 1 FROM news_versions r
        WHERE r.id = v.restricted_from_version_id AND r.news_id = v.news_id
          AND r.approval IS NOT NULL AND r.state IN ('live', 'superseded')
          AND r.title = v.title AND r.summary = v.summary AND r.body = v.body AND r.links = v.links
          AND r.cta IS NOT DISTINCT FROM v.cta AND r.event_id IS NOT DISTINCT FROM v.event_id
          AND r.season_id IS NOT DISTINCT FROM v.season_id AND r.form_url IS NOT DISTINCT FROM v.form_url
          AND r.related_team_ids = v.related_team_ids AND r.tags = v.tags AND r.credits = v.credits
          AND (COALESCE(r.seo, '{}'::jsonb) - 'ogImageMediaId') = (COALESCE(v.seo, '{}'::jsonb) - 'ogImageMediaId')
          AND (v.seo -> 'ogImageMediaId' IS NULL OR v.seo -> 'ogImageMediaId' = r.seo -> 'ogImageMediaId')
          AND (v.cover IS NULL OR v.cover = r.cover)
          AND news_jsonb_subsequence(v.gallery, r.gallery) AND news_jsonb_subsequence(v.attachments, r.attachments)
          AND news_jsonb_subsequence(to_jsonb(v.body_images), to_jsonb(r.body_images))
          AND v.surfaces <@ COALESCE(r.approved_surfaces, r.surfaces)
          AND COALESCE(v.approved_surfaces, v.surfaces) <@ COALESCE(r.approved_surfaces, r.surfaces)
          AND (r.expires_at IS NULL OR v.expires_at <= r.expires_at)
          AND (v.approved_featured_until IS NULL
               OR r.featured_ended_at IS NULL AND v.approved_featured_until <= r.approved_featured_until)
          AND (v.approved_email IS NULL OR v.approved_email = r.approved_email)
          AND v.approved_publish_at IS NOT DISTINCT FROM COALESCE(r.approved_publish_at, r.published_at))
$$;
COMMENT ON FUNCTION news_version_narrows(news_versions) IS
    'A restrictive change (approval restricted) of the version it names: that version went out (approved, live or superseded); the texts are its; the Media, the surfaces, the end, the featuring and the e-mail only narrow; the publication time is its (docs/news-workflow.md).';
