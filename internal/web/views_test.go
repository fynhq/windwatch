package web

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/fynhq/windwatch/internal/i18n"
	"github.com/fynhq/windwatch/internal/model"
)

func TestRenderFailureReturnsServerError(t *testing.T) {
	srv, _, _ := newWebTestServer(t)
	srv.pages = template.Must(template.New("layout").Parse(`{{template "missing" .}}`))
	recorder := httptest.NewRecorder()
	srv.render(recorder, "missing", http.StatusOK, nil)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", recorder.Code)
	}
}

func TestFormatRelativeTime(t *testing.T) {
	catalogs, err := i18n.Load()
	if err != nil {
		t.Fatalf("i18n.Load: %v", err)
	}
	translator := catalogs.Translator(i18n.LangEN)
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		value time.Time
		want  string
	}{
		{time.Time{}, "Never"},
		{now.Add(-2 * time.Second), "just now"},
		{now.Add(-12 * time.Second), "12 seconds ago"},
		{now.Add(-3 * time.Minute), "3 min ago"},
		{now.Add(-2 * time.Hour), "2 hr ago"},
		{now.Add(-25 * time.Hour), "1 day ago"},
		{now.Add(-3 * 24 * time.Hour), "3 days ago"},
		{now.Add(time.Minute), "just now"},
	}
	for _, item := range cases {
		if got := formatRelativeTime(translator, now, item.value); got != item.want {
			t.Fatalf("formatRelativeTime(%s) = %q, want %q", item.value, got, item.want)
		}
	}
}

func TestDashboardOverall(t *testing.T) {
	catalogs, err := i18n.Load()
	if err != nil {
		t.Fatalf("i18n.Load: %v", err)
	}
	translator := catalogs.Translator(i18n.LangEN)
	cases := []struct {
		name  string
		total int
		up    int
		warn  int
		down  int
		pend  int
		pause int
		class string
		label string
	}{
		{"all up", 2, 2, 0, 0, 0, 0, "status-up", "All systems operational"},
		{"down wins", 2, 1, 1, 1, 0, 0, "status-down", "Some monitors are down"},
		{"warning", 2, 1, 1, 0, 0, 0, "status-warning", "Some warnings"},
		{"pending", 2, 1, 0, 0, 1, 0, "status-pending", "Waiting for first check"},
		{"all paused", 2, 0, 0, 0, 0, 2, "status-paused", "All monitors paused"},
	}
	for _, item := range cases {
		class, label := dashboardOverall(translator, item.total, item.up, item.warn, item.down, item.pend, item.pause)
		if class != item.class || label != item.label {
			t.Fatalf("%s: got (%s, %q), want (%s, %q)", item.name, class, label, item.class, item.label)
		}
	}
}

func TestPublicOverallIgnoresPaused(t *testing.T) {
	cases := []struct {
		name  string
		total int
		up    int
		warn  int
		down  int
		pend  int
		pause int
		class string
		key   string
	}{
		{"paused only", 2, 0, 0, 0, 0, 2, "status-paused", "public.allPaused"},
		{"paused with up", 2, 1, 0, 0, 0, 1, "status-up", "public.allOperational"},
		{"down wins", 2, 1, 0, 1, 0, 0, "status-down", "public.someDown"},
		{"warning", 2, 1, 1, 0, 0, 0, "status-warning", "public.someAttention"},
		{"pending", 2, 1, 0, 0, 1, 0, "status-warning", "public.someAttention"},
		{"empty", 0, 0, 0, 0, 0, 0, "status-pending", "public.noMonitors"},
	}
	for _, item := range cases {
		key, class := publicOverall(item.total, item.up, item.warn, item.down, item.pend, item.pause)
		if key != item.key || class != item.class {
			t.Fatalf("%s: got (%s, %s), want (%s, %s)", item.name, key, class, item.key, item.class)
		}
	}
}

func TestBuildRecentChart(t *testing.T) {
	catalogs, err := i18n.Load()
	if err != nil {
		t.Fatalf("i18n.Load: %v", err)
	}
	translator := catalogs.Translator(i18n.LangEN)
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	checks := []model.CheckSummary{
		{CheckedAt: now, Status: model.CheckUp, Latency: 50 * time.Millisecond},
		{CheckedAt: now.Add(-time.Hour), Status: model.CheckDown, Latency: 100 * time.Millisecond},
		{CheckedAt: now.Add(-2 * time.Hour), Status: model.CheckWarning, Latency: 30 * time.Millisecond},
		{CheckedAt: now.Add(-3 * time.Hour), Status: model.CheckUp, Latency: 20 * time.Millisecond},
	}
	chart, latency := buildRecentChart(translator, checks, 24, time.UTC)
	if !chart.HasData || len(chart.Bars) != 4 {
		t.Fatalf("recent chart hasData=%v bars=%d, want true/4", chart.HasData, len(chart.Bars))
	}
	wantClasses := []string{"bar-up", "bar-mixed", "bar-down", "bar-up"}
	for index, want := range wantClasses {
		if got := chart.Bars[index].Class; got != want {
			t.Fatalf("recent bar %d class = %q, want %q", index, got, want)
		}
	}
	if len(latency.LinePaths) != 2 {
		t.Fatalf("recent latency paths = %d, want 2 segments around the failed check", len(latency.LinePaths))
	}
	if len(latency.AreaPaths) != 2 || len(latency.Points) != 3 {
		t.Fatalf("recent latency areas = %d, points = %d, want 2/3", len(latency.AreaPaths), len(latency.Points))
	}
	if latency.Points[0].Solo || !latency.Points[2].Solo || !latency.Points[2].Last {
		t.Fatal("recent latency solo/last markers are wrong")
	}
	if latency.MaxLabel != "100 ms" || latency.MidLabel != "50 ms" {
		t.Fatalf("recent latency scale labels = %q/%q, want 100 ms/50 ms", latency.MaxLabel, latency.MidLabel)
	}
	if !latency.ShowAvg || latency.GradientID == "" {
		t.Fatal("recent latency average line or gradient id missing")
	}
	if want := "Min 20 ms · Avg 33 ms · Peak 50 ms"; latency.StatsLabel != want {
		t.Fatalf("recent latency stats = %q, want %q", latency.StatsLabel, want)
	}
	if chart.BarLabel == "" || chart.Hint == "" || chart.AriaLabel == "" {
		t.Fatal("recent chart labels are incomplete")
	}
	if latency.Label == "" || latency.Hint == "" || latency.AriaLabel == "" || latency.MaxLabel == "" {
		t.Fatal("recent latency labels are incomplete")
	}
}

func TestBuildHourlyChart(t *testing.T) {
	catalogs, err := i18n.Load()
	if err != nil {
		t.Fatalf("i18n.Load: %v", err)
	}
	translator := catalogs.Translator(i18n.LangEN)
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	firstHour := now.Add(-23 * time.Hour)
	buckets := []model.HourBucket{
		{Start: firstHour, Total: 2, Up: 2, AvgLatency: 10 * time.Millisecond},
		{Start: firstHour.Add(time.Hour), Total: 2, Up: 1, Warning: 1, AvgLatency: 20 * time.Millisecond},
		{Start: firstHour.Add(2 * time.Hour), Total: 2, Down: 2, AvgLatency: 50 * time.Millisecond},
		{Start: firstHour.Add(3 * time.Hour), Total: 2, Up: 2, AvgLatency: 30 * time.Millisecond},
	}
	chart, latency := buildHourlyChart(translator, now, buckets, time.UTC)
	if !chart.HasData || len(chart.Bars) != 24 {
		t.Fatalf("hourly chart hasData=%v bars=%d, want true/24", chart.HasData, len(chart.Bars))
	}
	wantClasses := []string{"bar-up", "bar-mixed", "bar-down", "bar-up"}
	for index, want := range wantClasses {
		if got := chart.Bars[index].Class; got != want {
			t.Fatalf("hourly bar %d class = %q, want %q", index, got, want)
		}
	}
	if len(latency.LinePaths) != 2 {
		t.Fatalf("hourly latency paths = %d, want 2 segments around the failed hour", len(latency.LinePaths))
	}
	if len(latency.AreaPaths) != 2 || len(latency.Points) != 3 {
		t.Fatalf("hourly latency areas = %d, points = %d, want 2/3", len(latency.AreaPaths), len(latency.Points))
	}
	if latency.MaxLabel != "40 ms" || latency.MidLabel != "20 ms" {
		t.Fatalf("hourly latency scale labels = %q/%q, want 40 ms/20 ms", latency.MaxLabel, latency.MidLabel)
	}
}

func TestBuildDailyChartBreaksOnFailureLatency(t *testing.T) {
	catalogs, err := i18n.Load()
	if err != nil {
		t.Fatalf("i18n.Load: %v", err)
	}
	translator := catalogs.Translator(i18n.LangEN)
	today := time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC)
	buckets := []model.HourBucket{
		{Start: today.AddDate(0, 0, -3), Total: 4, Up: 4, AvgLatency: 10 * time.Millisecond},
		{Start: today.AddDate(0, 0, -2), Total: 4, Down: 4, AvgLatency: 50 * time.Millisecond},
		{Start: today.AddDate(0, 0, -1), Total: 4, Up: 4, AvgLatency: 30 * time.Millisecond},
	}
	chart, latency := buildDailyChart(translator, today.Add(12*time.Hour), buckets, 3, time.UTC, "monitor.uptime30dChart")
	if !chart.HasData || len(chart.Bars) != 3 {
		t.Fatalf("daily chart hasData=%v bars=%d, want true/3", chart.HasData, len(chart.Bars))
	}
	wantClasses := []string{"bar-up", "bar-down", "bar-up"}
	for index, want := range wantClasses {
		if got := chart.Bars[index].Class; got != want {
			t.Fatalf("daily bar %d class = %q, want %q", index, got, want)
		}
	}
	if len(latency.LinePaths) != 2 {
		t.Fatalf("daily latency paths = %d, want 2 segments around the failed day", len(latency.LinePaths))
	}
	if len(latency.AreaPaths) != 2 || len(latency.Points) != 2 {
		t.Fatalf("daily latency areas = %d, points = %d, want 2/2", len(latency.AreaPaths), len(latency.Points))
	}
	if !latency.Points[0].Solo || !latency.Points[1].Solo || !latency.Points[1].Last {
		t.Fatal("daily latency solo/last markers are wrong")
	}
}

func TestNiceLatencyCeil(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want time.Duration
	}{
		{time.Millisecond, time.Millisecond},
		{30 * time.Millisecond, 40 * time.Millisecond},
		{50 * time.Millisecond, 100 * time.Millisecond},
		{100 * time.Millisecond, 100 * time.Millisecond},
		{120 * time.Millisecond, 200 * time.Millisecond},
		{250 * time.Millisecond, 400 * time.Millisecond},
		{999 * time.Millisecond, time.Second},
	}
	for _, item := range cases {
		if got := niceLatencyCeil(item.in); got != item.want {
			t.Fatalf("niceLatencyCeil(%s) = %s, want %s", item.in, got, item.want)
		}
	}
}

func TestBuildLatencyChartEmptyAndAllFailed(t *testing.T) {
	catalogs, err := i18n.Load()
	if err != nil {
		t.Fatalf("i18n.Load: %v", err)
	}
	translator := catalogs.Translator(i18n.LangEN)
	if chart := buildLatencyChart(translator, nil, "start", "end", "lg-test"); chart.HasData {
		t.Fatal("empty data should produce no latency chart")
	}
	failed := []chartDatum{
		{Title: "failed", HasData: true, Latency: 0},
		{Title: "missing"},
	}
	if chart := buildLatencyChart(translator, failed, "start", "end", "lg-test"); chart.HasData {
		t.Fatal("failed or missing data should produce no latency chart")
	}
}

func TestBuildCheckBarsPadsAndOrders(t *testing.T) {
	catalogs, err := i18n.Load()
	if err != nil {
		t.Fatalf("i18n.Load: %v", err)
	}
	translator := catalogs.Translator(i18n.LangEN)
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	checks := []model.CheckSummary{
		{CheckedAt: now, Status: model.CheckUp},
		{CheckedAt: now.Add(-time.Minute), Status: model.CheckDown},
	}
	bars := buildCheckBars(translator, checks, 4, time.UTC)
	want := []string{"bar-empty", "bar-empty", "bar-down", "bar-up"}
	if len(bars) != len(want) {
		t.Fatalf("bars = %d, want %d", len(bars), len(want))
	}
	for index, class := range want {
		if bars[index].Class != class {
			t.Fatalf("bar %d class = %q, want %q", index, bars[index].Class, class)
		}
	}
	empty := buildCheckBars(translator, nil, 3, time.UTC)
	if len(empty) != 3 {
		t.Fatalf("empty bars = %d, want 3", len(empty))
	}
	for index, bar := range empty {
		if bar.Class != "bar-empty" {
			t.Fatalf("empty bar %d class = %q", index, bar.Class)
		}
	}
}

func TestBuildPublicHistoryBars(t *testing.T) {
	catalogs, err := i18n.Load()
	if err != nil {
		t.Fatalf("i18n.Load: %v", err)
	}
	translator := catalogs.Translator(i18n.LangEN)
	location := time.UTC
	today := time.Date(2026, 10, 29, 0, 0, 0, 0, location)
	buckets := []model.HourBucket{
		{Start: today.AddDate(0, 0, -2), Total: 4, Up: 4},
		{Start: today.AddDate(0, 0, -1), Total: 4, Up: 3, Down: 1},
	}
	bars := buildPublicHistoryBars(translator, buckets, today, 3, location)
	if len(bars) != 3 {
		t.Fatalf("history bars = %d, want 3", len(bars))
	}
	if bars[0].Class != "bar-empty" || bars[1].Class != "bar-up" || bars[2].Class != "bar-down" {
		t.Fatalf("history classes = %q, %q, %q", bars[0].Class, bars[1].Class, bars[2].Class)
	}
	if bars[2].Title == "" {
		t.Fatal("history bar title is empty")
	}
}

func TestNotificationReasonKey(t *testing.T) {
	cases := []struct {
		name      string
		kind      string
		dedupeKey string
		want      string
	}{
		{"structured down", model.NotificationKindDown, "down:1:1000", "notification.reason.down"},
		{"structured up", model.NotificationKindUp, "up:1:2000", "notification.reason.recovery"},
		{"structured remind_down", model.NotificationKindRemindDown, "remind_down:1:1000:2", "notification.reason.down"},
		{"structured warn_cert", model.NotificationKindWarnCert, "warn_cert:1:fp:14", "notification.reason.warning"},
		{"structured warn_domain", model.NotificationKindWarnDomain, "warn_domain:example.com:3000:30", "notification.reason.warning"},
		{"structured remind_warning", model.NotificationKindRemindWarning, "remind_warning:1:cert:fp:14:1000:2", "notification.reason.warning"},
		{"structured up wins over legacy down prefix", model.NotificationKindUp, "down:1:1000", "notification.reason.recovery"},
		{"structured remind_down wins over legacy up prefix", model.NotificationKindRemindDown, "up:1:2000", "notification.reason.down"},
		{"structured warn_cert wins over legacy up prefix", model.NotificationKindWarnCert, "up:1:2000", "notification.reason.warning"},
		{"structured kind without legacy key", model.NotificationKindWarnCert, "", "notification.reason.warning"},
		{"legacy down fallback", "", "down:1:1000", "notification.reason.down"},
		{"legacy remind_down fallback", "", "remind_down:1:1000:2", "notification.reason.down"},
		{"legacy up fallback", "", "up:1:2000", "notification.reason.recovery"},
		{"legacy warn_cert fallback", "", "warn_cert:1:fp:14", "notification.reason.warning"},
		{"legacy warn_domain fallback", "", "warn_domain:example.com:3000:30", "notification.reason.warning"},
		{"legacy remind_warning fallback", "", "remind_warning:1:cert:fp:14:1000:2", "notification.reason.warning"},
		{"unknown legacy prefix", "", "test:1:2026-11-02T00:00:00Z", ""},
		{"empty legacy key", "", "", ""},
		{"delivery test key", "", "delivery-test", ""},
	}
	for _, item := range cases {
		if got := notificationReasonKey(item.kind, item.dedupeKey); got != item.want {
			t.Fatalf("%s: notificationReasonKey(%q, %q) = %q, want %q", item.name, item.kind, item.dedupeKey, got, item.want)
		}
	}
}

func TestGroupPublicMonitorOptions(t *testing.T) {
	catalogs, err := i18n.Load()
	if err != nil {
		t.Fatalf("i18n.Load: %v", err)
	}
	translator := catalogs.Translator(i18n.LangEN)
	options := []publicMonitorOption{
		{ID: 1, Name: "Site A", Type: model.MonitorTypeHTTP},
		{ID: 2, Name: "DB port", Type: model.MonitorTypeTCP},
		{ID: 3, Name: "Site B", Type: model.MonitorTypeHTTP},
		{ID: 4, Name: "Heartbeat", Type: model.MonitorTypePush},
	}
	groups := groupPublicMonitorOptions(translator, options)
	if len(groups) != 3 {
		t.Fatalf("groups = %d, want 3 (docker absent)", len(groups))
	}
	if groups[0].TypeLabel != "HTTP(S) website" || groups[1].TypeLabel != "TCP port" || groups[2].TypeLabel != "Push heartbeat" {
		t.Fatalf("group labels = %q, %q, %q", groups[0].TypeLabel, groups[1].TypeLabel, groups[2].TypeLabel)
	}
	if len(groups[0].Options) != 2 || groups[0].Options[0].ID != 1 || groups[0].Options[1].ID != 3 {
		t.Fatalf("http group options = %+v, want IDs 1 then 3", groups[0].Options)
	}
	if got := groupPublicMonitorOptions(translator, nil); len(got) != 0 {
		t.Fatalf("empty options groups = %d, want 0", len(got))
	}
}
