-- +goose Up
ALTER TABLE ladders ADD COLUMN weight_mode VARCHAR(16) NOT NULL DEFAULT 'uniform';

-- +goose Down
ALTER TABLE ladders DROP COLUMN weight_mode;
