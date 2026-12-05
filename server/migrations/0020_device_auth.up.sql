CREATE TABLE IF NOT EXISTS kubetty_device_codes (
  id UUID PRIMARY KEY,
  device_code_hash BYTEA NOT NULL UNIQUE,
  user_code TEXT NOT NULL UNIQUE,
  client_name TEXT NOT NULL DEFAULT '',
  client_os TEXT NOT NULL DEFAULT '',
  client_version TEXT NOT NULL DEFAULT '',
  client_ip TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  expires_at TIMESTAMPTZ NOT NULL,
  last_polled_at TIMESTAMPTZ NULL,
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'denied', 'redeemed')),
  user_id UUID NULL REFERENCES kubetty_users(id) ON DELETE CASCADE,
  device_name TEXT NOT NULL DEFAULT '',
  decided_at TIMESTAMPTZ NULL,
  redeemed_at TIMESTAMPTZ NULL,
  device_token_id UUID NULL
);

CREATE INDEX IF NOT EXISTS kubetty_device_codes_expiry_idx ON kubetty_device_codes(expires_at);

CREATE TABLE IF NOT EXISTS kubetty_device_tokens (
  id UUID PRIMARY KEY,
  user_id UUID NOT NULL REFERENCES kubetty_users(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  token_hash BYTEA NOT NULL,
  client_os TEXT NOT NULL DEFAULT '',
  client_version TEXT NOT NULL DEFAULT '',
  client_ip TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  expires_at TIMESTAMPTZ NOT NULL,
  last_used_at TIMESTAMPTZ NULL,
  revoked_at TIMESTAMPTZ NULL
);

CREATE INDEX IF NOT EXISTS kubetty_device_tokens_user_idx ON kubetty_device_tokens(user_id);

CREATE TABLE IF NOT EXISTS kubetty_rate_limits (
  bucket TEXT NOT NULL,
  window_start TIMESTAMPTZ NOT NULL,
  hits INTEGER NOT NULL,
  PRIMARY KEY (bucket, window_start)
);
