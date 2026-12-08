package analysis

import (
	"testing"
	"time"

	"github.com/Alain-L/quellog/parser"
)

// sqlRunMessages runs the SQL analyzer over messages of one backend.
func sqlRunMessages(msgs ...string) SQLMetrics {
	a := NewSQLAnalyzer()
	base := time.Date(2026, 12, 7, 1, 27, 23, 0, time.UTC)
	for i, msg := range msgs {
		e := parser.LogEntry{Timestamp: base.Add(time.Duration(i) * time.Millisecond), Message: "[625] " + msg, PID: "625"}
		a.Process(&e)
	}
	return a.Finalize()
}

// TestSQLDetailParametersWhateverTheFormat pins one extended-protocol
// execution as PostgreSQL 17 logs it: in stderr the parameters come on a
// "DETAIL:  Parameters:" line of their own; in csvlog and jsonlog they come
// in the same record, which the parsers join as " DETAIL: Parameters: ...".
// Both give the same query, and its slowest run keeps the parameters.
func TestSQLDetailParametersWhateverTheFormat(t *testing.T) {
	const exec = "db=shop,user=shop_worker,app=shop-worker LOG:  duration: 512.000 ms  execute <unnamed>: UPDATE products SET stock = stock + 10 WHERE id = $1"
	stderr := sqlRunMessages(exec, "db=shop,user=shop_worker,app=shop-worker DETAIL:  Parameters: $1 = '2'")
	csv := sqlRunMessages(exec + " DETAIL: Parameters: $1 = '2'")
	for name, m := range map[string]SQLMetrics{"stderr": stderr, "csv": csv} {
		if len(m.QueryStats) != 1 {
			t.Fatalf("%s: %d queries, want 1", name, len(m.QueryStats))
		}
		for normalized, st := range m.QueryStats {
			if normalized != "update products set stock = stock + ? where id = ?" {
				t.Errorf("%s: normalized query %q", name, normalized)
			}
			if st.SlowestRun == nil || st.SlowestRun.Parameters != "$1 = '2'" {
				t.Errorf("%s: slowest run %+v, want parameters $1 = '2'", name, st.SlowestRun)
			}
		}
	}
}
