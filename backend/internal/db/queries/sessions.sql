-- name: InsertLoginSession :exec
INSERT INTO login_sessions (sid, sub, expires_at) VALUES ($1, $2, $3)
ON CONFLICT (sid) DO NOTHING;

-- name: LoginSessionExists :one
SELECT EXISTS(SELECT 1 FROM login_sessions WHERE sid = $1 AND expires_at > now());

-- name: DeleteExpiredLoginSessions :exec
DELETE FROM login_sessions WHERE expires_at <= now();

-- name: DeleteLoginSession :exec
DELETE FROM login_sessions WHERE sid = $1;

-- name: DeleteLoginSessionsBySub :exec
DELETE FROM login_sessions WHERE sub = $1;
