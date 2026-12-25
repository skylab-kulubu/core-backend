SET LOCAL lock_timeout = '5s';

-- The short links of a News and the clicks on them, by day
-- (docs/news-workflow.md "Short link", "Measures").
--
-- urls.news_id is the News whose page a link opens, whoever made it. The
-- clicks on such a link are counted in news_click_days with the click row
-- itself; the counts stay when the click rows are deleted. No person,
-- address or browser in them.
--
-- The release before neither reads nor writes either: a click it takes while
-- this one starts is in url_hits alone.
ALTER TABLE urls ADD COLUMN IF NOT EXISTS news_id UUID REFERENCES news (id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS urls_news_idx ON urls (news_id) WHERE news_id IS NOT NULL;
COMMENT ON COLUMN urls.news_id IS
    'The News whose page the link opens; its clicks are counted for the News (news_click_days).';

CREATE TABLE IF NOT EXISTS news_click_days (
    news_id   UUID   NOT NULL REFERENCES news (id) ON DELETE CASCADE,
    -- In Europe/Istanbul.
    day       DATE   NOT NULL,
    -- A channel the statistics know, 'other', or '' for an untagged click.
    source    TEXT   NOT NULL,
    clicks    BIGINT NOT NULL DEFAULT 0,
    -- Those of clicks from a QR code.
    scans     BIGINT NOT NULL DEFAULT 0,
    -- Link previews and crawlers, not in clicks.
    automated BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (news_id, day, source),
    CONSTRAINT news_click_days_count_check CHECK (LEAST(scans, automated) >= 0 AND clicks >= scans)
);
COMMENT ON TABLE news_click_days IS
    'The clicks on a News''s short links by day and channel (docs/news-workflow.md "Measures"). Counted with the click row, kept as long as the News.';

-- The links made before, once: whatever follows the page's path (utm_*) does
-- not matter. The main site's pages, the sandbox's own address among them.
UPDATE urls u SET news_id = n.id
FROM (
    SELECT id, regexp_match(url, '^https?://(?:[A-Za-z0-9-]+\.)*yildizskylab\.com/(haberler|duyurular)/([a-z0-9-]+)/?(?:[?#].*)?$') AS page
    FROM urls
) target
JOIN news n ON target.page[2] IN (n.slug, n.published_slug)
    AND n.kind = CASE target.page[1] WHEN 'haberler' THEN 'haber' ELSE 'duyuru' END
WHERE u.id = target.id AND u.news_id IS NULL;

-- Their clicks so far, told apart as shorturl.newsClickOf does.
INSERT INTO news_click_days (news_id, day, source, clicks, scans, automated)
SELECT news_id, day,
       CASE lower(btrim(source))
           WHEN '' THEN ''
           WHEN 'instagram' THEN 'instagram' WHEN 'ig' THEN 'instagram' WHEN 'insta' THEN 'instagram'
           WHEN 'whatsapp' THEN 'whatsapp' WHEN 'wa' THEN 'whatsapp' WHEN 'wp' THEN 'whatsapp'
           WHEN 'linkedin' THEN 'linkedin' WHEN 'in' THEN 'linkedin' WHEN 'li' THEN 'linkedin'
           WHEN 'youtube' THEN 'youtube' WHEN 'yt' THEN 'youtube'
           WHEN 'email' THEN 'email' WHEN 'ma' THEN 'email' WHEN 'mail' THEN 'email'
           WHEN 'e-mail' THEN 'email' WHEN 'e-posta' THEN 'email' WHEN 'eposta' THEN 'email'
           WHEN 'x' THEN 'x' WHEN 'twitter' THEN 'x'
           WHEN 'website' THEN 'website' WHEN 'web' THEN 'website' WHEN 'site' THEN 'website'
           WHEN 'qr' THEN 'qr'
           ELSE 'other'
       END,
       count(*) FILTER (WHERE NOT automated),
       count(*) FILTER (WHERE NOT automated AND scan),
       count(*) FILTER (WHERE automated)
FROM (
    SELECT u.news_id, (h.at AT TIME ZONE 'Europe/Istanbul')::date AS day,
           COALESCE(NULLIF(btrim(h.utm_source), ''), substring(u.url FROM '[?&]utm_source=([^&#]*)'), '') AS source,
           h.utm_medium = 'qr' OR h.utm_source = 'qr' AS scan,
           lower(h.user_agent) ~ 'bot|crawl|spider|preview|facebookexternalhit|whatsapp/|curl/|python|go-http-client|headless' AS automated
    FROM url_hits h
    JOIN urls u ON u.id = h.url_id
    WHERE u.news_id IS NOT NULL
) click
GROUP BY 1, 2, 3
ON CONFLICT (news_id, day, source) DO NOTHING;
