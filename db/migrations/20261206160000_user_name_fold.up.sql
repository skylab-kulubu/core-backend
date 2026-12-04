-- The Member search by name (docs/club-members.md, "Which Members a name
-- finds"; SkyMail ticket 25): a person's given or family name, folded, starts
-- with what was typed. core_name_fold folds the Turkish letters to the ones
-- typed without a Turkish keyboard (ı, I, İ → i; ç → c; ğ → g; ö → o; ş → s;
-- ü → u; â, î, û → a, i, u; the combining dot above U+0307 that a decomposed
-- İ leaves is dropped), then lower-cases: "kivanc" finds "Kıvanç". Go's
-- user.FoldName is the same (a test holds them together). The two indexes serve the prefix as a range in
-- byte order (text_pattern_ops), on the active rows the search reads. No
-- personal data is added: the names are already in the row.
CREATE OR REPLACE FUNCTION core_name_fold(name TEXT) RETURNS TEXT
    LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
    AS $$ SELECT lower(translate(name, 'ıİIîÎçÇğĞöÖşŞüÜûÛâÂ' || U&'\0307', 'iiiiiccggoossuuuuaa')) $$;

CREATE INDEX IF NOT EXISTS users_first_name_fold_idx
    ON users (core_name_fold(first_name) text_pattern_ops) WHERE account_state = 'active';
CREATE INDEX IF NOT EXISTS users_last_name_fold_idx
    ON users (core_name_fold(last_name) text_pattern_ops) WHERE account_state = 'active';
