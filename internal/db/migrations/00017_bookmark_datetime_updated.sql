-- +goose Up
ALTER TABLE bookmarks ADD COLUMN ko_datetime_updated TEXT;

-- +goose Down
ALTER TABLE bookmarks DROP COLUMN ko_datetime_updated;
