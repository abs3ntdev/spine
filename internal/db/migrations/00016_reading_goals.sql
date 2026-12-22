-- +goose Up
CREATE TABLE reading_goals (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    year INTEGER NOT NULL CHECK (year BETWEEN 2000 AND 9999),
    target INTEGER NOT NULL CHECK (target BETWEEN 1 AND 10000),
    PRIMARY KEY (user_id, year)
);

-- +goose Down
DROP TABLE reading_goals;
