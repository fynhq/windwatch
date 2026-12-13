package web

import (
	"fmt"
	"strings"
	"time"

	"github.com/fynhq/windwatch/internal/i18n"
	"github.com/fynhq/windwatch/internal/model"
)

const recentCheckLimit = 30

type statusBar struct {
	Class string
	Title string
}

type historyBar struct {
	X      float64
	Y      float64
	Width  float64
	Height float64
	Class  string
	Title  string
}

type historyChart struct {
	HasData    bool
	Bars       []historyBar
	StartLabel string
	EndLabel   string
	BarLabel   string
	Hint       string
	AriaLabel  string
}

type latencyPoint struct {
	X        float64
	Y        float64
	HitX     float64
	HitWidth float64
	Title    string
	Solo     bool
	Last     bool
}

type latencyChart struct {
	HasData    bool
	GradientID string
	LinePaths  []string
	AreaPaths  []string
	Points     []latencyPoint
	StartLabel string
	EndLabel   string
	Label      string
	MaxLabel   string
	MidLabel   string
	AvgY       float64
	ShowAvg    bool
	StatsLabel string
	Hint       string
	AriaLabel  string
}

func buildCheckBars(translator *i18n.Translator, checks []model.CheckSummary, limit int, location *time.Location) []statusBar {
	if limit <= 0 {
		limit = recentCheckLimit
	}
	if len(checks) > limit {
		checks = checks[:limit]
	}
	bars := make([]statusBar, limit)
	empty := statusBar{Class: "bar-empty", Title: translator.T("common.noData")}
	for index := 0; index < limit-len(checks); index++ {
		bars[index] = empty
	}
	for index, check := range checks {
		class := "bar-down"
		switch check.Status {
		case model.CheckUp:
			class = "bar-up"
		case model.CheckWarning:
			class = "bar-mixed"
		}
		title := formatTime(translator, check.CheckedAt, location) + " · " + checkStatusLabel(translator, check.Status)
		if check.Latency > 0 {
			title += " · " + formatLatency(check.Latency)
		}
		bars[limit-1-index] = statusBar{Class: class, Title: title}
	}
	return bars
}

func summarizeHourBuckets(translator *i18n.Translator, now time.Time, buckets []model.HourBucket) string {
	byStart := make(map[int64]model.HourBucket, len(buckets))
	for _, bucket := range buckets {
		byStart[bucket.Start.UnixMilli()] = bucket
	}
	currentHour := now.UTC().Truncate(time.Hour)
	firstHour := currentHour.Add(-23 * time.Hour)
	var upHours, warningHours, downHours int
	for index := 0; index < 24; index++ {
		bucket, ok := byStart[firstHour.Add(time.Duration(index)*time.Hour).UnixMilli()]
		if !ok || bucket.Total == 0 {
			continue
		}
		switch {
		case bucket.Down == bucket.Total:
			downHours++
		case bucket.Up+bucket.Warning == bucket.Total:
			upHours++
		default:
			warningHours++
		}
	}
	return translator.Tf("monitor.hourlySummary", upHours, warningHours, downHours)
}

func buildRecentChart(translator *i18n.Translator, checks []model.CheckSummary, limit int, location *time.Location) (historyChart, latencyChart) {
	if limit <= 0 {
		limit = recentCheckLimit
	}
	if len(checks) > limit {
		checks = checks[:limit]
	}
	if len(checks) == 0 {
		return historyChart{}, latencyChart{}
	}
	data := make([]chartDatum, 0, len(checks))
	for index := len(checks) - 1; index >= 0; index-- {
		check := checks[index]
		ratio := 0.0
		class := "bar-down"
		switch check.Status {
		case model.CheckUp:
			ratio = 1
			class = "bar-up"
		case model.CheckWarning:
			ratio = 1
			class = "bar-mixed"
		}
		title := formatChartMoment(translator, check.CheckedAt, location) + " · " + checkStatusLabel(translator, check.Status)
		if check.Latency > 0 {
			title += " · " + formatLatency(check.Latency)
		}
		chartLatency := check.Latency
		if check.Status == model.CheckDown {
			chartLatency = 0
		}
		data = append(data, chartDatum{
			Title: title, Class: class, HasData: true, Ratio: ratio, Latency: chartLatency,
		})
	}
	startLabel := formatChartMoment(translator, checks[len(checks)-1].CheckedAt, location)
	endLabel := formatChartMoment(translator, checks[0].CheckedAt, location)
	bars := buildHistoryChart(data, startLabel, endLabel)
	bars.BarLabel = translator.T("monitor.chartUptime")
	bars.Hint = translator.T("monitor.rangeChartHint")
	bars.AriaLabel = translator.T("monitor.recentStatus")
	latency := buildLatencyChart(translator, data, startLabel, endLabel, "lg-recent")
	latency.Label = translator.T("monitor.chartLatency")
	latency.Hint = translator.T("monitor.latencyChartHint")
	latency.AriaLabel = translator.T("monitor.recentStatus") + " · " + translator.T("monitor.chartLatency")
	return bars, latency
}

func buildHourlyChart(translator *i18n.Translator, now time.Time, buckets []model.HourBucket, location *time.Location) (historyChart, latencyChart) {
	if location == nil {
		location = time.UTC
	}
	byStart := make(map[int64]model.HourBucket, len(buckets))
	for _, bucket := range buckets {
		byStart[bucket.Start.UnixMilli()] = bucket
	}
	currentHour := now.UTC().Truncate(time.Hour)
	firstHour := currentHour.Add(-23 * time.Hour)
	data := make([]chartDatum, 0, 24)
	for index := 0; index < 24; index++ {
		hour := firstHour.Add(time.Duration(index) * time.Hour)
		label := hour.In(location).Format("15:04")
		bucket, ok := byStart[hour.UnixMilli()]
		if !ok || bucket.Total == 0 {
			data = append(data, chartDatum{Title: label + " · " + translator.T("common.noData")})
			continue
		}
		good := bucket.Up + bucket.Warning
		ratio := float64(good) / float64(bucket.Total)
		class := "bar-mixed"
		switch {
		case good == 0:
			class = "bar-down"
		case good == bucket.Total && bucket.Warning == 0:
			class = "bar-up"
		}
		title := label + " · " + formatPercent(good, bucket.Total)
		if bucket.AvgLatency > 0 {
			title += " · " + formatLatency(bucket.AvgLatency)
		}
		chartLatency := bucket.AvgLatency
		if bucket.Down > 0 {
			chartLatency = 0
		}
		data = append(data, chartDatum{
			Title: title, Class: class, HasData: true, Ratio: ratio, Latency: chartLatency,
		})
	}
	startLabel := firstHour.In(location).Format("15:04")
	endLabel := currentHour.In(location).Format("15:04")
	bars := buildHistoryChart(data, startLabel, endLabel)
	bars.BarLabel = translator.T("monitor.chartUptime")
	bars.Hint = translator.T("monitor.rangeChartHint")
	bars.AriaLabel = translator.T("monitor.history24h")
	latency := buildLatencyChart(translator, data, startLabel, endLabel, "lg-24h")
	latency.Label = translator.T("monitor.chartLatency")
	latency.Hint = translator.T("monitor.latencyChartHint")
	latency.AriaLabel = translator.T("monitor.history24h") + " · " + translator.T("monitor.chartLatency")
	return bars, latency
}

func buildDailyChart(translator *i18n.Translator, now time.Time, buckets []model.HourBucket, days int, location *time.Location, ariaKey string) (historyChart, latencyChart) {
	if days <= 0 {
		return historyChart{}, latencyChart{}
	}
	if location == nil {
		location = time.UTC
	}
	byStart := make(map[int64]model.HourBucket, len(buckets))
	for _, bucket := range buckets {
		byStart[bucket.Start.UnixMilli()] = bucket
	}

	localNow := now.In(location)
	end := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, location)
	start := end.AddDate(0, 0, -days)
	data := make([]chartDatum, 0, days)
	for index := 0; index < days; index++ {
		day := start.AddDate(0, 0, index)
		dateLabel := formatChartDate(translator, day, location)
		bucket, ok := byStart[day.UnixMilli()]
		if !ok || bucket.Total == 0 {
			data = append(data, chartDatum{Title: dateLabel + " · —"})
			continue
		}
		good := bucket.Up + bucket.Warning
		ratio := float64(good) / float64(bucket.Total)
		class := "bar-up"
		switch {
		case ratio < 0.95:
			class = "bar-down"
		case ratio < 0.999:
			class = "bar-mixed"
		}
		title := dateLabel + " · " + translator.Tf("monitor.uptimePercent", int(ratio*100+0.5))
		if bucket.AvgLatency > 0 {
			title += " · " + formatLatency(bucket.AvgLatency)
		}
		chartLatency := bucket.AvgLatency
		if bucket.Down > 0 {
			chartLatency = 0
		}
		data = append(data, chartDatum{
			Title: title, Class: class, HasData: true, Ratio: ratio, Latency: chartLatency,
		})
	}
	startLabel := formatChartDate(translator, start, location)
	endLabel := formatChartDate(translator, end.AddDate(0, 0, -1), location)
	bars := buildHistoryChart(data, startLabel, endLabel)
	bars.BarLabel = translator.T("monitor.chartUptime")
	bars.Hint = translator.T("monitor.dailyChartHint")
	bars.AriaLabel = translator.T(ariaKey)
	latency := buildLatencyChart(translator, data, startLabel, endLabel, fmt.Sprintf("lg-%dd", days))
	latency.Label = translator.T("monitor.chartLatency")
	latency.Hint = translator.T("monitor.latencyChartHint")
	latency.AriaLabel = translator.T(ariaKey) + " · " + translator.T("monitor.chartLatency")
	return bars, latency
}

func chartGeometry(count int) (step, width float64) {
	step = (chartPlotRight - chartPlotLeft) / float64(count)
	width = step * 0.62
	if width < 2 {
		width = 2
	}
	if width > 18 {
		width = 18
	}
	return step, width
}

func buildHistoryChart(data []chartDatum, startLabel, endLabel string) historyChart {
	chart := historyChart{StartLabel: startLabel, EndLabel: endLabel}
	if len(data) == 0 {
		return chart
	}
	step, width := chartGeometry(len(data))
	for index, datum := range data {
		x := chartPlotLeft + float64(index)*step
		if !datum.HasData {
			chart.Bars = append(chart.Bars, historyBar{
				X: x, Y: chartBaseY - 2, Width: width, Height: 2,
				Class: "bar-empty", Title: datum.Title,
			})
			continue
		}
		chart.HasData = true
		height := datum.Ratio * chartBarHeight
		if height < 2 {
			height = 2
		}
		chart.Bars = append(chart.Bars, historyBar{
			X: x, Y: chartBaseY - height, Width: width, Height: height,
			Class: datum.Class, Title: datum.Title,
		})
	}
	return chart
}

func niceLatencyCeil(value time.Duration) time.Duration {
	magnitude := time.Duration(1)
	for magnitude*10 <= value {
		magnitude *= 10
	}
	for _, factor := range []time.Duration{1, 2, 4, 10} {
		if magnitude*factor >= value {
			return magnitude * factor
		}
	}
	return magnitude * 10
}

func buildLatencyChart(translator *i18n.Translator, data []chartDatum, startLabel, endLabel, gradientID string) latencyChart {
	chart := latencyChart{StartLabel: startLabel, EndLabel: endLabel, GradientID: gradientID}
	var (
		maxLatency time.Duration
		minLatency time.Duration
		total      time.Duration
		count      int
	)
	for _, datum := range data {
		if !datum.HasData || datum.Latency <= 0 {
			continue
		}
		if datum.Latency > maxLatency {
			maxLatency = datum.Latency
		}
		if minLatency == 0 || datum.Latency < minLatency {
			minLatency = datum.Latency
		}
		total += datum.Latency
		count++
	}
	if count == 0 {
		return chart
	}
	scale := niceLatencyCeil(maxLatency)
	avg := total / time.Duration(count)
	step, width := chartGeometry(len(data))
	var segment strings.Builder
	segmentCount := 0
	firstX, lastX := 0.0, 0.0
	flush := func() {
		if segment.Len() == 0 {
			return
		}
		chart.LinePaths = append(chart.LinePaths, segment.String())
		chart.AreaPaths = append(chart.AreaPaths, fmt.Sprintf("%s L %.1f %.1f L %.1f %.1f Z", segment.String(), lastX, chartBaseY, firstX, chartBaseY))
		if segmentCount == 1 {
			chart.Points[len(chart.Points)-1].Solo = true
		}
		segment.Reset()
		segmentCount = 0
	}
	for index, datum := range data {
		if !datum.HasData || datum.Latency <= 0 {
			flush()
			continue
		}
		x := chartPlotLeft + float64(index)*step + width/2
		y := chartBaseY - (float64(datum.Latency)/float64(scale))*chartBarHeight
		if segment.Len() == 0 {
			fmt.Fprintf(&segment, "M %.1f %.1f", x, y)
			firstX = x
		} else {
			fmt.Fprintf(&segment, " L %.1f %.1f", x, y)
		}
		lastX = x
		segmentCount++
		chart.Points = append(chart.Points, latencyPoint{
			X: x, Y: y,
			HitX: chartPlotLeft + float64(index)*step, HitWidth: step,
			Title: datum.Title,
		})
	}
	flush()
	chart.Points[len(chart.Points)-1].Last = true
	chart.HasData = true
	chart.MaxLabel = formatLatency(scale)
	chart.MidLabel = formatLatency(scale / 2)
	chart.AvgY = chartBaseY - (float64(avg)/float64(scale))*chartBarHeight
	chart.ShowAvg = count >= 2
	chart.StatsLabel = strings.Join([]string{
		translator.Tf("monitor.latencyMinStat", formatLatency(minLatency)),
		translator.Tf("monitor.latencyAvgStat", formatLatency(avg)),
		translator.Tf("monitor.latencyMaxStat", formatLatency(maxLatency)),
	}, " · ")
	return chart
}

func formatChartDate(translator *i18n.Translator, value time.Time, location *time.Location) string {
	if location == nil {
		location = time.UTC
	}
	value = value.In(location)
	if translator.Lang() == i18n.LangZH {
		return value.Format("01-02")
	}
	return value.Format("Jan 2")
}

func formatChartMoment(translator *i18n.Translator, value time.Time, location *time.Location) string {
	if location == nil {
		location = time.UTC
	}
	value = value.In(location)
	if translator.Lang() == i18n.LangZH {
		return value.Format("01-02 15:04")
	}
	return value.Format("Jan 2 15:04")
}

func secondsLabel(duration time.Duration) string {
	return fmt.Sprintf("%ds", int(duration/time.Second))
}
