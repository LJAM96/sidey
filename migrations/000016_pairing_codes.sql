CREATE TABLE companion_pairing_codes (
    code_hash text PRIMARY KEY,
    name text NOT NULL,
    scopes text[] NOT NULL,
    expires_at timestamptz NOT NULL
);
