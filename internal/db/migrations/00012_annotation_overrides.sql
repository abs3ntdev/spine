-- +goose Up
-- CrossPoint PUT is an unversioned reader snapshot. A cleared note needs
-- the same protection as a nonempty one, independently of color edits.
ALTER TABLE annotations
    ADD COLUMN web_note_override BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN web_color_override BOOLEAN NOT NULL DEFAULT FALSE;

-- Before these flags, both web and native KOReader edits left an update
-- timestamp. Preserve those values rather than trust an older snapshot.
UPDATE annotations SET web_note_override = TRUE, web_color_override = TRUE
WHERE NOT deleted AND ko_datetime_updated <> '';

-- +goose Down
ALTER TABLE annotations
    DROP COLUMN web_note_override,
    DROP COLUMN web_color_override;
