SET LOCAL lock_timeout = '5s';

-- 20261225310000 added this NOT VALID. Validating it here, after it has
-- committed, scans the table while it is still read and written
-- (SHARE UPDATE EXCLUSIVE).
ALTER TABLE urls VALIDATE CONSTRAINT urls_page_news_id_fkey;

-- The links made before, once: whatever follows the page's path (utm_*) does
-- not matter. The main site's pages, the sandbox's own address among them.
-- They stay their makers': none becomes the News's shared link.
UPDATE urls u SET page_news_id = n.id
FROM (
    SELECT id, regexp_match(url, '^https?://(?:[A-Za-z0-9-]+\.)*yildizskylab\.com/(haberler|duyurular)/([a-z0-9-]+)/?(?:[?#].*)?$') AS page
    FROM urls
) target
JOIN news n ON target.page[2] IN (n.slug, n.published_slug)
    AND n.kind = CASE target.page[1] WHEN 'haberler' THEN 'haber' ELSE 'duyuru' END
WHERE u.id = target.id AND u.page_news_id IS NULL;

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
    SELECT u.page_news_id AS news_id, (h.at AT TIME ZONE 'Europe/Istanbul')::date AS day,
           COALESCE(NULLIF(btrim(h.utm_source), ''), substring(u.url FROM '[?&]utm_source=([^&#]*)'), '') AS source,
           h.utm_medium = 'qr' OR h.utm_source = 'qr' AS scan,
           lower(h.user_agent) ~ 'bot|crawl|spider|preview|facebookexternalhit|whatsapp/|curl/|python|go-http-client|headless' AS automated
    FROM url_hits h
    JOIN urls u ON u.id = h.url_id
    WHERE u.page_news_id IS NOT NULL
) click
GROUP BY 1, 2, 3
ON CONFLICT (news_id, day, source) DO NOTHING;
