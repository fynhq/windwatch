package web

import (
	"fmt"
	"strings"
	"time"

	"github.com/fynhq/windwatch/internal/i18n"
	"github.com/fynhq/windwatch/internal/model"
)

type eventRow struct {
	MonitorID   int64
	MonitorName string
	TypeLabel   string
	TypeClass   string
	Started     string
	Ended       string
	Duration    string
	Message     string
	Ongoing     bool
	SearchText  string
}

type monitorCard struct {
	ID             int64
	Name           string
	TypeShort      string
	Target         string
	StatusClass    string
	StatusKey      string
	StatusLabel    string
	SearchText     string
	LastCheckAgo   string
	LastCheckTitle string
	LastLatency    string
	IntervalLabel  string
	Uptime24       string
	Bars           []statusBar
	BarsSummary    string
	BarsStart      string
	BarsEnd        string
	Inactive       bool
	ShowInterval   bool
	ShowLatency    bool
	ShowLastCheck  bool
	RowTitle       string
}

type dashboardPage struct {
	pageData
	Monitors     []monitorCard
	Total        int
	Up           int
	Warning      int
	Down         int
	Pending      int
	Paused       int
	OverallClass string
	OverallLabel string
	SummaryLabel string
	HasMonitors  bool
}

type monitorDetailPage struct {
	pageData
	Monitor monitorDetailView
}

type monitorDetailView struct {
	ID                int64
	Name              string
	TypeShort         string
	Target            string
	Method            string
	IsPush            bool
	Enabled           bool
	StatusClass       string
	StatusLabel       string
	StatusSince       string
	StatusSinceAgo    string
	LastCheckAgo      string
	LastCheckTitle    string
	LastLatency       string
	LastError         string
	Interval          string
	Timeout           string
	FailThreshold     int
	RecoverThreshold  int
	Uptime24          string
	Uptime7d          string
	Uptime30d         string
	Uptime90d         string
	AvgLatency24      string
	RecentBarsSummary string
	BarsSummary       string
	ChartRecent       historyChart
	Chart24           historyChart
	Chart30           historyChart
	Chart90           historyChart
	LatencyRecent     latencyChart
	Latency24         latencyChart
	Latency30         latencyChart
	Latency90         latencyChart
	YearHeatmap       yearHeatmapView
	Events            []eventRow
	ProxyName         string
	NotificationLabel string
	ShowConfig        bool
	CertEnabled       bool
	Cert              *certificateDetailView
	PushURL           string
	PushToken         string
	PushLastHeartbeat string
}

type certificateDetailView struct {
	Issuer      string
	Subject     string
	Expires     string
	Days        string
	Fingerprint string
	Warning     bool
}

type eventsPage struct {
	pageData
	Events       []eventRow
	HasEvents    bool
	OngoingCount int
}

type monitorTypesPage struct {
	pageData
}

type monitorFormPage struct {
	pageData
	IsEdit     bool
	Type       model.MonitorType
	TypeShort  string
	Action     string
	CancelURL  string
	Values     monitorFormValues
	Proxies    []proxyOption
	Channels   []notificationChannelOption
	ShowHTTP   bool
	ShowTCP    bool
	ShowDocker bool
	ShowPush   bool
	ShowProxy  bool
}

type notificationChannelOption struct {
	ID        int64
	Name      string
	TypeLabel string
	Enabled   bool
	Selected  bool
}

type monitorFormValues struct {
	Name                   string
	Interval               string
	Timeout                string
	FailThreshold          string
	RecoverThreshold       string
	ProxyID                string
	ChannelIDs             []string
	WarningReminderCount   string
	WarningReminderMinutes string
	FailureReminderCount   string
	FailureReminderMinutes string
	URL                    string
	Method                 string
	ExpectedStatus         string
	Keyword                string
	FollowRedirects        bool
	TLSSkipVerify          bool
	CertCheck              bool
	CertWarnDays           string
	Host                   string
	Port                   string
	DockerContainer        string
	DockerHealthy          bool
	NotifyEnabled          bool
}

func (s *Server) monitorTarget(translator *i18n.Translator, monitor model.Monitor) string {
	if monitor.Type == model.MonitorTypePush {
		return translator.T("monitor.pushTarget")
	}
	return monitor.Target()
}

func monitorTypeLabel(translator *i18n.Translator, monitorType model.MonitorType) string {
	switch monitorType {
	case model.MonitorTypeHTTP:
		return translator.T("monitor.type.http")
	case model.MonitorTypeTCP:
		return translator.T("monitor.type.tcp")
	case model.MonitorTypeDocker:
		return translator.T("monitor.type.docker")
	case model.MonitorTypePush:
		return translator.T("monitor.type.push")
	default:
		return string(monitorType)
	}
}

func monitorTypeShortLabel(translator *i18n.Translator, monitorType model.MonitorType) string {
	switch monitorType {
	case model.MonitorTypeHTTP:
		return translator.T("monitor.typeShort.http")
	case model.MonitorTypeTCP:
		return translator.T("monitor.typeShort.tcp")
	case model.MonitorTypeDocker:
		return translator.T("monitor.typeShort.docker")
	case model.MonitorTypePush:
		return translator.T("monitor.typeShort.push")
	default:
		return string(monitorType)
	}
}

type monitorStatusView struct {
	Class    string
	Key      string
	LabelKey string
}

func monitorStatusViewFor(enabled bool, status model.MonitorStatus) monitorStatusView {
	if !enabled {
		return monitorStatusView{Class: "status-paused", Key: "paused", LabelKey: "status.paused"}
	}
	switch status {
	case model.StatusUp:
		return monitorStatusView{Class: "status-up", Key: "up", LabelKey: "status.up"}
	case model.StatusDown:
		return monitorStatusView{Class: "status-down", Key: "down", LabelKey: "status.down"}
	case model.StatusWarning:
		return monitorStatusView{Class: "status-warning", Key: "warning", LabelKey: "status.warning"}
	default:
		return monitorStatusView{Class: "status-pending", Key: "pending", LabelKey: "status.pending"}
	}
}

func statusClass(enabled bool, status model.MonitorStatus) string {
	return monitorStatusViewFor(enabled, status).Class
}

func statusLabel(translator *i18n.Translator, enabled bool, status model.MonitorStatus) string {
	return translator.T(monitorStatusViewFor(enabled, status).LabelKey)
}

func statusKey(enabled bool, status model.MonitorStatus) string {
	return monitorStatusViewFor(enabled, status).Key
}

func dashboardOverall(translator *i18n.Translator, total, up, warning, down, pending, paused int) (string, string) {
	class := "status-up"
	label := translator.T("dashboard.overallAllUp")
	switch {
	case down > 0:
		class = "status-down"
		label = translator.T("dashboard.overallDown")
	case warning > 0:
		class = "status-warning"
		label = translator.T("dashboard.overallWarning")
	case pending > 0:
		class = "status-pending"
		label = translator.T("dashboard.overallPending")
	case total > 0 && up == 0 && paused == total:
		class = "status-paused"
		label = translator.T("dashboard.overallPaused")
	}
	return class, label
}

func summarizeChecks(translator *i18n.Translator, checks []model.CheckSummary, limit int) string {
	if limit <= 0 {
		limit = recentCheckLimit
	}
	if len(checks) > limit {
		checks = checks[:limit]
	}
	if len(checks) == 0 {
		return translator.T("dashboard.noChecks")
	}
	var up, warning, down int
	for _, check := range checks {
		switch check.Status {
		case model.CheckUp:
			up++
		case model.CheckWarning:
			warning++
		default:
			down++
		}
	}
	return translator.Tf("dashboard.recentSummary", up, warning, down)
}

func checkBarRange(translator *i18n.Translator, now time.Time, checks []model.CheckSummary, limit int) (string, string) {
	if limit <= 0 {
		limit = recentCheckLimit
	}
	if len(checks) > limit {
		checks = checks[:limit]
	}
	if len(checks) == 0 {
		return translator.T("common.noData"), translator.T("common.now")
	}
	oldest := checks[len(checks)-1]
	newest := checks[0]
	return formatRelativeTime(translator, now, oldest.CheckedAt), formatRelativeTime(translator, now, newest.CheckedAt)
}

func checkStatusLabel(translator *i18n.Translator, status string) string {
	switch status {
	case model.CheckUp:
		return translator.T("status.up")
	case model.CheckWarning:
		return translator.T("status.warning")
	default:
		return translator.T("status.down")
	}
}

func eventTypeLabel(translator *i18n.Translator, eventType model.EventType) string {
	switch eventType {
	case model.EventUp:
		return translator.T("event.up")
	case model.EventDown:
		return translator.T("event.down")
	case model.EventWarnCert:
		return translator.T("event.warn_cert")
	default:
		return string(eventType)
	}
}

func eventTypeClass(eventType model.EventType) string {
	switch eventType {
	case model.EventUp:
		return "status-up"
	case model.EventWarnCert:
		return "status-warning"
	default:
		return "status-down"
	}
}

const (
	chartPlotLeft  = 8.0
	chartPlotRight = 712.0
	chartBaseY     = 140.0
	chartBarHeight = 118.0
)

func buildEventRows(translator *i18n.Translator, events []model.Event, includeMonitor bool, location *time.Location, now time.Time) []eventRow {
	rows := make([]eventRow, 0, len(events))
	for _, event := range events {
		row := eventRow{
			MonitorID: event.MonitorID,
			TypeLabel: eventTypeLabel(translator, event.Type),
			TypeClass: eventTypeClass(event.Type),
			Started:   formatTime(translator, event.StartedAt, location),
			Message:   event.Message,
		}
		if includeMonitor {
			row.MonitorName = event.MonitorName
		}
		if event.EndedAt != nil {
			row.Ended = formatTime(translator, *event.EndedAt, location)
			row.Duration = i18n.FormatDuration(translator, event.EndedAt.Sub(event.StartedAt))
		} else if event.Type == model.EventDown {
			row.Ended = translator.T("events.ongoing")
			row.Duration = i18n.FormatDuration(translator, now.Sub(event.StartedAt))
			row.Ongoing = true
		}
		row.SearchText = strings.ToLower(row.MonitorName + " " + row.TypeLabel + " " + row.Message + " " + row.Started + " " + row.Duration)
		rows = append(rows, row)
	}
	return rows
}

func defaultFormValues() monitorFormValues {
	policy := model.DefaultNotificationPolicy()
	return monitorFormValues{
		Interval:               fmt.Sprintf("%d", model.DefaultIntervalSeconds),
		Timeout:                fmt.Sprintf("%d", model.DefaultTimeoutSeconds),
		FailThreshold:          fmt.Sprintf("%d", model.DefaultFailThreshold),
		RecoverThreshold:       fmt.Sprintf("%d", model.DefaultRecoverThreshold),
		WarningReminderCount:   fmt.Sprintf("%d", policy.WarningReminderCount),
		WarningReminderMinutes: fmt.Sprintf("%d", int(policy.WarningReminderInterval/time.Minute)),
		FailureReminderCount:   fmt.Sprintf("%d", policy.FailureReminderCount),
		FailureReminderMinutes: fmt.Sprintf("%d", int(policy.FailureReminderInterval/time.Minute)),
		Method:                 model.DefaultHTTPMethod,
		ExpectedStatus:         model.DefaultExpectedStatus,
		FollowRedirects:        model.DefaultFollowRedirects,
		CertCheck:              model.DefaultCertCheck,
		CertWarnDays:           fmt.Sprintf("%d", model.DefaultCertWarnDays),
		DockerHealthy:          model.DefaultDockerHealthy,
		NotifyEnabled:          true,
	}
}

func formValuesFromMonitor(monitor model.Monitor) monitorFormValues {
	policy := monitor.Reminders.Normalized()
	values := monitorFormValues{
		Name:                   monitor.Name,
		Interval:               fmt.Sprintf("%d", int(monitor.Interval/time.Second)),
		Timeout:                fmt.Sprintf("%d", int(monitor.Timeout/time.Second)),
		FailThreshold:          fmt.Sprintf("%d", monitor.FailThreshold),
		RecoverThreshold:       fmt.Sprintf("%d", monitor.RecoverThreshold),
		WarningReminderCount:   fmt.Sprintf("%d", policy.WarningReminderCount),
		WarningReminderMinutes: fmt.Sprintf("%d", int(policy.WarningReminderInterval/time.Minute)),
		FailureReminderCount:   fmt.Sprintf("%d", policy.FailureReminderCount),
		FailureReminderMinutes: fmt.Sprintf("%d", int(policy.FailureReminderInterval/time.Minute)),
		CertWarnDays:           fmt.Sprintf("%d", model.DefaultCertWarnDays),
		DockerHealthy:          model.DefaultDockerHealthy,
		NotifyEnabled:          monitor.NotifyEnabled,
	}
	if monitor.ProxyID != nil {
		values.ProxyID = fmt.Sprintf("%d", *monitor.ProxyID)
	}
	for _, channelID := range monitor.NotificationChannelIDs {
		values.ChannelIDs = append(values.ChannelIDs, fmt.Sprintf("%d", channelID))
	}
	if monitor.HTTP != nil {
		values.URL = monitor.HTTP.URL
		values.Method = monitor.HTTP.Method
		values.ExpectedStatus = monitor.HTTP.ExpectedStatus
		values.Keyword = monitor.HTTP.Keyword
		values.FollowRedirects = monitor.HTTP.FollowRedirects
		values.TLSSkipVerify = monitor.HTTP.TLSSkipVerify
		values.CertCheck = monitor.HTTP.CertCheck
		if monitor.HTTP.CertWarnDays > 0 {
			values.CertWarnDays = fmt.Sprintf("%d", monitor.HTTP.CertWarnDays)
		}
	}
	if monitor.TCP != nil {
		values.Host = monitor.TCP.Host
		values.Port = fmt.Sprintf("%d", monitor.TCP.Port)
	}
	if monitor.Docker != nil {
		values.DockerContainer = monitor.Docker.Container
		values.DockerHealthy = monitor.Docker.RequireHealthy
	}
	return values
}

func bucketsSince(buckets []model.HourBucket, since time.Time) []model.HourBucket {
	filtered := make([]model.HourBucket, 0, len(buckets))
	for _, bucket := range buckets {
		if !bucket.Start.Before(since) {
			filtered = append(filtered, bucket)
		}
	}
	return filtered
}
