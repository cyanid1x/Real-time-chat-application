package migrations

import "embed"

// FS embeds the SQL database migrations so both cmd/server and tests
// can apply goose migrations regardless of their working directory.
//
//go:embed *.sql
var FS embed.FS
