package sqlparse_test

import (
	"testing"

	"github.com/Diaszano/pgscope/internal/adapters/sqlparse"
	"github.com/Diaszano/pgscope/internal/domain/access"
	"github.com/Diaszano/pgscope/internal/sqlcorpus"
)

func check(sql string) error {
	facts, err := sqlparse.Inspect(sql)
	if err != nil {
		return err
	}
	return access.CheckRestricted(facts)
}

func TestCorpus(t *testing.T) {
	for _, sql := range sqlcorpus.Accepted {
		if err := check(sql); err != nil {
			t.Errorf("refused %q: %v", sql, err)
		}
	}
	for _, sql := range sqlcorpus.Rejected {
		if check(sql) == nil {
			t.Errorf("accepted %q", sql)
		}
	}
}
