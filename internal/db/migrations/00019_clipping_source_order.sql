-- +goose Up
ALTER TABLE annotations ADD COLUMN source_order INTEGER;

-- +goose Down
ALTER TABLE annotations DROP COLUMN source_order;
