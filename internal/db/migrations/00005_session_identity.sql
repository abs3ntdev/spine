-- +goose Up
ALTER TABLE reading_sessions
    DROP CONSTRAINT reading_sessions_user_id_session_id_key,
    ADD UNIQUE (user_id, device_id, session_id);

-- +goose Down
-- Fail rather than discard history if multiple devices have reused an ID.
ALTER TABLE reading_sessions
    DROP CONSTRAINT reading_sessions_user_id_device_id_session_id_key,
    ADD UNIQUE (user_id, session_id);
