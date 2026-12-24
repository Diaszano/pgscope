package sqlparse_test

import "testing"

func FuzzRestricted(f *testing.F) {
	for _, sql := range accepted {
		f.Add(sql)
	}
	for _, sql := range rejected {
		f.Add(sql)
	}
	f.Fuzz(func(t *testing.T, sql string) {
		if check(sql) == nil && check(sql+"\n;DELETE FROM t") == nil {
			t.Errorf("accepted %q followed by a DELETE", sql)
		}
	})
}
