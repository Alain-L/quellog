package output

import (
	"testing"
	"time"

	"github.com/Alain-L/quellog/analysis"
)

// TestAvgSessionTimeOverTimedSessions pins that the average session time
// divides the summed session times by the sessions that carried one, as
// session_stats does: a disconnection without a session time (or with
// 0:00:00.000) adds nothing to the sum and must not dilute the average.
func TestAvgSessionTimeOverTimedSessions(t *testing.T) {
	var m analysis.AggregatedMetrics
	m.Connections.ConnectionReceivedCount = 3
	m.Connections.DisconnectionCount = 3
	m.Connections.TotalSessionTime = 4 * time.Second
	m.Connections.SessionStats = analysis.DurationStats{Count: 2, Avg: 2 * time.Second}
	conn, ok := buildJSONData(m, []string{"connections"}, false)["connections"].(ConnectionsJSON)
	if !ok {
		t.Fatal("no connections section")
	}
	if conn.AvgSessionTime != "2s" {
		t.Errorf("avg_session_time = %q, want 2s", conn.AvgSessionTime)
	}
}
