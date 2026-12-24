package metrics

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// A renamed metric would leave an empty panel, which nobody notices until they
// need it.
func TestDashboardUsesExistingMetrics(t *testing.T) {
	data, err := os.ReadFile("../../deploy/helm/chess/files/dashboard.json")
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(data) {
		t.Fatal("the dashboard is not valid JSON")
	}

	QueueSize.WithLabelValues("test") // a metric without labels yet is not listed
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	exists := map[string]bool{}
	for _, f := range families {
		exists[f.GetName()] = true
	}

	used := map[string]bool{}
	for _, name := range regexp.MustCompile(`\bchess_[a-z_]+`).FindAllString(string(data), -1) {
		for _, suffix := range []string{"_bucket", "_sum", "_count"} {
			name = strings.TrimSuffix(name, suffix)
		}
		used[name] = true
		if !exists[name] {
			t.Errorf("the dashboard uses %s, which does not exist", name)
		}
	}
	for name := range exists {
		if strings.HasPrefix(name, "chess_") && !used[name] {
			t.Errorf("%s is not on the dashboard", name)
		}
	}
}
