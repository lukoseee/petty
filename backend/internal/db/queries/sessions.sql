-- name: InsertLoginSession :exec
INSERT INTO login_sessions (sid, sub) VALUES ($1, $2)
ON CONFLICT (sid) DO NOTHING;

-- name: LoginSessionExists :one
SELECT EXISTS(SELECT 1 FROM login_sessions WHERE sid = $1);

-- name: DeleteLoginSession :exec
DELETE FROM login_sessions WHERE sid = $1;

-- name: DeleteLoginSessionsBySub :exec
DELETE FROM login_sessions WHERE sub = $1;
