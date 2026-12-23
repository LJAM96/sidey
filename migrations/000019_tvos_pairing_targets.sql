-- Network target recorded when an Apple TV is paired from the dashboard.
-- The device service needs these values to open the tvOS RemotePairing tunnel
-- for install / refresh jobs; store them next to the device row instead of
-- relying on operator-only environment variables.

CREATE TABLE IF NOT EXISTS tvos_pairing_targets (
    device_id  uuid PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE,
    address    text NOT NULL,
    port       integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
    identifier text NOT NULL,
    paired_at  timestamptz NOT NULL DEFAULT now()
);
