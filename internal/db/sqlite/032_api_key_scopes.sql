-- 032 API key scopes, display prefix, and last-used telemetry
ALTER TABLE user_api_key ADD COLUMN scopes TEXT NOT NULL DEFAULT '*';
ALTER TABLE user_api_key ADD COLUMN key_prefix TEXT NOT NULL DEFAULT '';
ALTER TABLE user_api_key ADD COLUMN last_used_at DATETIME;
ALTER TABLE user_api_key ADD COLUMN last_used_ip TEXT NOT NULL DEFAULT '';
