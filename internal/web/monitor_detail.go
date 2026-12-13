package web

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/fynhq/windwatch/internal/i18n"
	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/store"
)

func (s *Server) handleMonitorDetail(w http.ResponseWriter, r *http.Request, auth model.AuthInfo) {
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "error.monitorNotFound")
		return
	}
	loadMonitor := s.store.MonitorConfigByID
	if auth.Admin.IsAdmin() {
		loadMonitor = s.store.MonitorByID
	}
	monitor, err := loadMonitor(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.renderError(w, r, http.StatusNotFound, "error.monitorNotFound")
		return
	}
	if err != nil {
		s.log.Error("load monitor detail", "monitor_id", id, "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}

	now := s.now().UTC()
	stats24, err := s.store.UptimeStats(r.Context(), id, now.Add(-24*time.Hour))
	if err != nil {
		s.log.Error("load 24h stats", "monitor_id", id, "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	stats7d, err := s.store.UptimeStats(r.Context(), id, now.Add(-7*24*time.Hour))
	if err != nil {
		s.log.Error("load 7d stats", "monitor_id", id, "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	combined, err := s.store.UptimeStatsForMonitorsCombinedMany(r.Context(), []int64{id}, []time.Time{
		longRangeStart(now, 30),
		longRangeStart(now, 90),
	}, now)
	if err != nil {
		s.log.Error("load long-range stats", "monitor_id", id, "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	stats30 := combined[0][id]
	stats90 := combined[1][id]
	buckets, err := s.store.HourlyBucketsForMonitor(r.Context(), id, now.Add(-24*time.Hour))
	if err != nil {
		s.log.Error("load detail buckets", "monitor_id", id, "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	location := s.timezone(r.Context())
	localNow := now.In(location)
	today := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, location)
	daily, err := s.store.DailyBucketsForMonitors(r.Context(), []int64{id}, today.AddDate(0, 0, -365), today.AddDate(0, 0, 1), location)
	if err != nil {
		s.log.Error("load daily buckets", "monitor_id", id, "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	dailyAll := daily[id]
	daily90 := bucketsSince(dailyAll, today.AddDate(0, 0, -90))
	daily30 := bucketsSince(dailyAll, today.AddDate(0, 0, -30))
	checks, err := s.store.RecentCheckSummaries(r.Context(), id, recentCheckLimit)
	if err != nil {
		s.log.Error("load recent checks", "monitor_id", id, "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	events, err := s.store.RecentEvents(r.Context(), id, 10)
	if err != nil {
		s.log.Error("load monitor events", "monitor_id", id, "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}

	page := s.buildMonitorDetailPage(r, auth, monitor, checks, events, stats24, stats7d, stats30, stats90, buckets, dailyAll, daily30, daily90, now)
	s.populateMonitorExtras(r, &page.Monitor, page.I18n, page.Location, monitor, now, auth.Admin.IsAdmin())
	s.render(w, "monitor_detail", http.StatusOK, page)
}

func (s *Server) populateMonitorExtras(r *http.Request, view *monitorDetailView, translator *i18n.Translator, location *time.Location, monitor model.Monitor, now time.Time, isAdmin bool) {
	view.ShowConfig = isAdmin
	if isAdmin {
		view.NotificationLabel = s.monitorNotificationLabel(r, translator, monitor)
		if monitor.ProxyID != nil {
			if proxy, err := s.store.ProxyByID(r.Context(), *monitor.ProxyID); err == nil {
				view.ProxyName = proxy.Name
			}
		}
	}
	if monitor.HTTP != nil {
		if monitor.HTTP.CertCheck {
			view.CertEnabled = true
			if cert, err := s.store.LatestCertificate(r.Context(), monitor.ID); err == nil {
				days := int(cert.NotAfter.Sub(now).Hours() / 24)
				view.Cert = &certificateDetailView{
					Issuer:      cert.Issuer,
					Subject:     cert.Subject,
					Expires:     formatTime(translator, cert.NotAfter, location),
					Days:        fmt.Sprintf("%d", days),
					Fingerprint: cert.Fingerprint,
					Warning:     days <= monitor.HTTP.CertWarnDays,
				}
			}
		}
	}
	if monitor.Type == model.MonitorTypePush && isAdmin {
		if token, err := s.store.PushTokenByMonitorID(r.Context(), monitor.ID); err == nil {
			plaintext, err := s.cipher.Decrypt(token.TokenEnc)
			if err == nil {
				view.PushToken = plaintext
				view.PushURL = s.requestScheme(r) + "://" + s.requestHost(r) + "/api/push/" + plaintext
				view.PushLastHeartbeat = formatTime(translator, token.LastHeartbeat, location)
			} else {
				s.log.Warn("decrypt push token", "monitor_id", monitor.ID, "error", err)
			}
		}
	}
}

func (s *Server) monitorNotificationLabel(r *http.Request, translator *i18n.Translator, monitor model.Monitor) string {
	if !monitor.NotifyEnabled {
		return translator.T("monitor.notificationsOff")
	}
	if len(monitor.NotificationChannelIDs) == 0 {
		return translator.T("monitor.notificationsNone")
	}
	channels, err := s.store.ListNotificationChannels(r.Context())
	if err != nil {
		s.log.Warn("load notification channels for detail", "monitor_id", monitor.ID, "error", err)
		return translator.T("monitor.notificationsNone")
	}
	byID := make(map[int64]model.NotificationChannel, len(channels))
	for _, channel := range channels {
		byID[channel.ID] = channel
	}
	names := make([]string, 0, len(monitor.NotificationChannelIDs))
	for _, channelID := range monitor.NotificationChannelIDs {
		channel, ok := byID[channelID]
		if !ok {
			continue
		}
		name := channel.Name
		if !channel.Enabled {
			name += " (" + translator.T("notification.disabled") + ")"
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return translator.T("monitor.notificationsNone")
	}
	separator := ", "
	if translator.Lang() == i18n.LangZH {
		separator = "、"
	}
	return strings.Join(names, separator)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request, auth model.AuthInfo) {
	events, err := s.store.RecentEvents(r.Context(), 0, 200)
	if err != nil {
		s.log.Error("load events", "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	data := s.authenticatedPage(r, auth, "events.title")
	rows := buildEventRows(data.I18n, events, true, data.Location, s.now())
	page := eventsPage{
		pageData:  data,
		Events:    rows,
		HasEvents: len(rows) > 0,
	}
	for _, row := range rows {
		if row.Ongoing {
			page.OngoingCount++
		}
	}
	s.render(w, "events", http.StatusOK, page)
}

func (s *Server) buildMonitorDetailPage(r *http.Request, auth model.AuthInfo, monitor model.Monitor, checks []model.CheckSummary, events []model.Event, stats24, stats7d, stats30, stats90 model.UptimeStats, buckets, daily365, daily30, daily90 []model.HourBucket, now time.Time) monitorDetailPage {
	data := s.authenticatedPage(r, auth, "monitor.title")
	data.Title = monitor.Name
	data.BackURL = "/"
	translator := data.I18n

	chartRecent, latencyRecent := buildRecentChart(translator, checks, recentCheckLimit, data.Location)
	chart24, latency24 := buildHourlyChart(translator, now, buckets, data.Location)
	chart30, latency30 := buildDailyChart(translator, now, daily30, 30, data.Location, "monitor.uptime30dChart")
	chart90, latency90 := buildDailyChart(translator, now, daily90, 90, data.Location, "monitor.uptime90dChart")

	view := monitorDetailView{
		ID:                monitor.ID,
		Name:              monitor.Name,
		TypeShort:         monitorTypeShortLabel(translator, monitor.Type),
		Target:            s.monitorTarget(translator, monitor),
		IsPush:            monitor.Type == model.MonitorTypePush,
		Enabled:           monitor.Enabled,
		StatusClass:       statusClass(monitor.Enabled, monitor.State.Status),
		StatusLabel:       statusLabel(translator, monitor.Enabled, monitor.State.Status),
		StatusSince:       formatTime(translator, monitor.State.StatusSince, data.Location),
		StatusSinceAgo:    formatRelativeTime(translator, now, monitor.State.StatusSince),
		LastCheckAgo:      formatRelativeTime(translator, now, monitor.State.LastCheck),
		LastCheckTitle:    formatTime(translator, monitor.State.LastCheck, data.Location),
		LastError:         monitor.State.LastError,
		Interval:          secondsLabel(monitor.Interval),
		Timeout:           secondsLabel(monitor.Timeout),
		FailThreshold:     monitor.FailThreshold,
		RecoverThreshold:  monitor.RecoverThreshold,
		Uptime24:          formatPercent(stats24.Up+stats24.Warning, stats24.Total),
		Uptime7d:          formatPercent(stats7d.Up+stats7d.Warning, stats7d.Total),
		Uptime30d:         formatPercent(stats30.Up+stats30.Warning, stats30.Total),
		Uptime90d:         formatPercent(stats90.Up+stats90.Warning, stats90.Total),
		AvgLatency24:      formatLatency(stats24.AvgLatency),
		LastLatency:       "—",
		RecentBarsSummary: summarizeChecks(translator, checks, recentCheckLimit),
		BarsSummary:       summarizeHourBuckets(translator, now, buckets),
		ChartRecent:       chartRecent,
		Chart24:           chart24,
		Chart30:           chart30,
		Chart90:           chart90,
		LatencyRecent:     latencyRecent,
		Latency24:         latency24,
		Latency30:         latency30,
		Latency90:         latency90,
		YearHeatmap:       buildYearHeatmap(translator, now, daily365, data.Location),
		Events:            buildEventRows(translator, events, false, data.Location, now),
	}
	if monitor.HTTP != nil {
		view.Method = monitor.HTTP.Method
	}
	if len(checks) > 0 {
		view.LastLatency = formatLatency(checks[0].Latency)
	}
	return monitorDetailPage{pageData: data, Monitor: view}
}
