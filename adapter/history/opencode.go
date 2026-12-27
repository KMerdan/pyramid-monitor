package history

import (
	"context"
	"database/sql"
	"net/url"
	"time"

	_ "modernc.org/sqlite"
)

// Project only counters, routing and occurrence metadata. Do not retrieve
// message bodies, parts, user content or credentials from the database.
const legacyQuery = `
SELECT m.id,m.session_id,m.time_created,coalesce(json_extract(m.data,'$.path.cwd'),s.directory),
       json_extract(m.data,'$.modelID'),json_extract(m.data,'$.tokens.input'),
       json_extract(m.data,'$.tokens.output'),json_extract(m.data,'$.tokens.reasoning'),
       json_extract(m.data,'$.tokens.cache.read'),json_extract(m.data,'$.tokens.cache.write')
  FROM message m JOIN session s ON m.session_id=s.id
 WHERE json_extract(m.data,'$.role')='assistant' LIMIT ?`

const currentQuery = `
SELECT m.id,m.session_id,m.time_created,s.directory,
       json_extract(m.data,'$.model.id'),json_extract(m.data,'$.tokens.input'),
       json_extract(m.data,'$.tokens.output'),json_extract(m.data,'$.tokens.reasoning'),
       json_extract(m.data,'$.tokens.cache.read'),json_extract(m.data,'$.tokens.cache.write')
  FROM session_message m JOIN session_v2 s ON m.session_id=s.id
 WHERE m.type='assistant' AND (s.fork_session_id IS NULL OR m.time_created>=s.time_created) LIMIT ?`

func database(ctx context.Context, path string, projects map[string]string) (batch, error) {
	var b batch
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=query_only(1)&_pragma=trusted_schema(0)&_pragma=busy_timeout(500)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return b, ErrSource
	}
	defer db.Close()
	var v2 int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('session_v2','session_message')").Scan(&v2); err != nil {
		return b, ErrSource
	}
	q := legacyQuery
	if v2 == 2 {
		q = currentQuery
	}
	const maxRows = 250000
	rows, err := db.QueryContext(ctx, q, maxRows+1)
	if err != nil {
		return b, ErrSource
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		n++
		if n > maxRows {
			b.partial = true
			break
		}
		var id, session, cwd string
		var model sql.NullString
		var ms int64
		var c counters
		if err := rows.Scan(&id, &session, &ms, &cwd, &model, &c.Input, &c.Output, &c.Reasoning, &c.Read, &c.Write); err != nil {
			b.partial = true
			continue
		}
		if projects[cwd] == "" {
			continue
		}
		if id == "" || ms <= 0 {
			b.partial = true
			continue
		}
		key := digest("opencode", id)
		b.add("opencode", projects[cwd], session, key, key, model.String, time.UnixMilli(ms), c)
	}
	if rows.Err() != nil {
		return batch{}, ErrSource
	}
	return b, nil
}
