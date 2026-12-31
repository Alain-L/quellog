package output

import (
	"testing"

	"github.com/Alain-L/quellog/analysis"
)

// TestReportRefreshSecondsOnlyInFollow pins that the report carries its
// reload interval only when --follow sets one: a plain report stays a
// snapshot, its payload unchanged.
func TestReportRefreshSecondsOnlyInFollow(t *testing.T) {
	meta := func(info HTMLReportInfo) map[string]interface{} {
		return buildReportData(analysis.AggregatedMetrics{}, info, []string{"all"})["meta"].(map[string]interface{})
	}
	if v, ok := meta(HTMLReportInfo{})["refresh_seconds"]; ok {
		t.Errorf("plain report has refresh_seconds = %v", v)
	}
	if v := meta(HTMLReportInfo{RefreshSeconds: 300})["refresh_seconds"]; v != 300 {
		t.Errorf("follow report refresh_seconds = %v, want 300", v)
	}
}
