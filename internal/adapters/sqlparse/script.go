package sqlparse

import (
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"

	"github.com/Diaszano/pgscope/internal/domain/access"
)

// CheckScript refuses a COPY from or to the client: pgscope never answers it, so the connection would wait
// forever. It also refuses text it cannot parse, which could hide one.
func CheckScript(sql string) error {
	if strings.Contains(sql, "\x00") { // the parser stops at a zero byte
		return access.NotAllowed()
	}
	tree, err := pg.Parse(sql, pg.ParseDefault)
	if err != nil {
		return access.NotAllowed()
	}
	for _, statement := range tree.GetStmts() {
		// COPY is only a statement of its own, and PROGRAM keeps its command in the filename.
		if c := statement.GetStmt().GetCopyStmt(); c != nil && c.GetFilename() == "" {
			return access.NotAllowed()
		}
	}
	return nil
}
