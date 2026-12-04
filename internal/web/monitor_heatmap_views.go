package web

import (
	"strings"
	"time"

	"github.com/fynhq/windwatch/internal/i18n"
	"github.com/fynhq/windwatch/internal/model"
)

type yearHeatmapView struct {
	HasData    bool
	Months     []yearHeatmapMonth
	Rows       []yearHeatmapRow
	RangeLabel string
	Summary    string
	AriaLabel  string
}

type yearHeatmapMonth struct {
	Label string
	Span  int
}

type yearHeatmapRow struct {
	Label string
	Cells []yearHeatmapCell
}

type yearHeatmapCell struct {
	Class string
	Title string
}

func buildYearHeatmap(translator *i18n.Translator, now time.Time, buckets []model.HourBucket, location *time.Location) yearHeatmapView {
	const weeks = 53
	if location == nil {
		location = time.UTC
	}
	localNow := now.In(location)
	today := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, location)
	weekdayOffset := (int(today.Weekday()) + 6) % 7
	start := today.AddDate(0, 0, -weekdayOffset-weeks*7+7)

	byDay := make(map[int64]model.HourBucket, len(buckets))
	for _, bucket := range buckets {
		local := bucket.Start.In(location)
		dayStart := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, location)
		byDay[dayStart.UnixMilli()] = bucket
	}

	weekdayLabels := make([]string, 7)
	weekdayLabels[0] = translator.T("monitor.weekdayMonday")
	weekdayLabels[2] = translator.T("monitor.weekdayWednesday")
	weekdayLabels[4] = translator.T("monitor.weekdayFriday")
	rows := make([]yearHeatmapRow, 7)
	for index := range rows {
		rows[index].Label = weekdayLabels[index]
	}

	var (
		months       []yearHeatmapMonth
		currentMonth time.Month
		monthStart   int
		monthLabel   string
		hasData      bool
		dataDays     int
		downDays     int
		warnDays     int
		totalChecks  int
		goodChecks   int
	)

	for week := 0; week < weeks; week++ {
		weekStart := start.AddDate(0, 0, week*7)
		if week == 0 {
			currentMonth = weekStart.Month()
			monthLabel = shortMonthLabel(translator, weekStart)
			monthStart = week
		} else if weekStart.Month() != currentMonth {
			months = append(months, yearHeatmapMonth{Label: monthLabel, Span: week - monthStart})
			currentMonth = weekStart.Month()
			monthLabel = shortMonthLabel(translator, weekStart)
			monthStart = week
		}

		for day := 0; day < 7; day++ {
			date := weekStart.AddDate(0, 0, day)
			cell := yearHeatmapCell{Class: "heat-empty"}
			if date.After(today) {
				cell.Class = "heat-future"
				rows[day].Cells = append(rows[day].Cells, cell)
				continue
			}

			bucket, ok := byDay[date.UnixMilli()]
			if !ok || bucket.Total == 0 {
				cell.Title = formatChartDate(translator, date, location) + " · " + translator.T("common.noData")
				rows[day].Cells = append(rows[day].Cells, cell)
				continue
			}

			good := bucket.Up + bucket.Warning
			ratio := float64(good) / float64(bucket.Total)
			dateLabel := formatChartDate(translator, date, location)
			percent := formatPercent(good, bucket.Total)
			switch {
			case ratio < 0.95:
				cell.Class = "heat-down"
				cell.Title = dateLabel + " · " + translator.T("status.down") + " · " + percent
				downDays++
			case bucket.Warning > 0 && bucket.Down == 0:
				cell.Class = "heat-warn"
				cell.Title = dateLabel + " · " + translator.T("status.warning") + " · " + percent
				warnDays++
			case ratio < 0.99:
				cell.Class = "heat-1"
				cell.Title = dateLabel + " · " + percent
			case ratio < 0.995:
				cell.Class = "heat-2"
				cell.Title = dateLabel + " · " + percent
			case ratio < 0.999:
				cell.Class = "heat-3"
				cell.Title = dateLabel + " · " + percent
			default:
				cell.Class = "heat-4"
				cell.Title = dateLabel + " · " + percent
			}
			hasData = true
			dataDays++
			totalChecks += bucket.Total
			goodChecks += good
			rows[day].Cells = append(rows[day].Cells, cell)
		}
	}
	months = append(months, yearHeatmapMonth{Label: monthLabel, Span: weeks - monthStart})

	view := yearHeatmapView{
		HasData:    hasData,
		Months:     months,
		Rows:       rows,
		RangeLabel: start.Format("2006-01") + " — " + today.Format("2006-01"),
	}
	if !hasData || dataDays == 0 {
		view.Summary = translator.T("monitor.noLongRangeData")
		view.AriaLabel = translator.T("monitor.uptime1yChart")
		return view
	}

	parts := []string{translator.Tf("monitor.yearAvailable", formatPercent(goodChecks, totalChecks))}
	if downDays == 1 {
		parts = append(parts, translator.T("monitor.yearDownDay"))
	} else if downDays > 1 {
		parts = append(parts, translator.Tf("monitor.yearDownDays", downDays))
	}
	if warnDays == 1 {
		parts = append(parts, translator.T("monitor.yearWarnDay"))
	} else if warnDays > 1 {
		parts = append(parts, translator.Tf("monitor.yearWarnDays", warnDays))
	}
	view.Summary = strings.Join(parts, " · ")
	view.AriaLabel = translator.T("monitor.uptime1yChart") + " · " + view.Summary
	return view
}

func shortMonthLabel(translator *i18n.Translator, value time.Time) string {
	return value.Format(translator.T("date.monthShort"))
}

type chartDatum struct {
	Title   string
	Class   string
	HasData bool
	Ratio   float64
	Latency time.Duration
}
