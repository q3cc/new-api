package operation_setting

import (
	"cmp"
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/config"
)

// FestiveThemes are the holiday themes the frontend can show.
var FestiveThemes = []string{"christmas", "new_year"}

// FestiveThemePeriod is when one holiday theme is shown.
type FestiveThemePeriod struct {
	Theme     string `json:"theme"`
	StartTime int64  `json:"start_time"` // unix seconds, inclusive
	EndTime   int64  `json:"end_time"`   // unix seconds, inclusive
}

// Overlaps reports whether the two periods have a second in common.
func (p FestiveThemePeriod) Overlaps(other FestiveThemePeriod) bool {
	return p.StartTime <= other.EndTime && other.StartTime <= p.EndTime
}

// FestiveThemePeriods is the stored period list.
type FestiveThemePeriods []FestiveThemePeriod

// UnmarshalJSON leaves out entries that do not decode, so one bad entry does
// not affect the others. It builds a new list because decoding into the old
// one would fill fields missing from the JSON with the old entries' values.
func (p *FestiveThemePeriods) UnmarshalJSON(data []byte) error {
	var entries []common.RawMessage
	if err := common.Unmarshal(data, &entries); err != nil {
		return err
	}
	periods := make(FestiveThemePeriods, 0, len(entries))
	for _, entry := range entries {
		var period FestiveThemePeriod
		if err := common.Unmarshal(entry, &period); err != nil {
			continue
		}
		periods = append(periods, period)
	}
	*p = periods
	return nil
}

// FestiveThemeSetting configures the holiday themes of the site. The frontend
// picks the theme to show from the periods and the current time.
type FestiveThemeSetting struct {
	Enabled bool                `json:"enabled"`
	Effects bool                `json:"effects"` // show animated effects
	Periods FestiveThemePeriods `json:"periods"`
}

var festiveThemeSetting = FestiveThemeSetting{
	Effects: true,
	Periods: FestiveThemePeriods{},
}

func init() {
	config.GlobalConfig.Register("festive_theme_setting", &festiveThemeSetting)
}

func GetFestiveThemeSetting() *FestiveThemeSetting {
	return &festiveThemeSetting
}

// ValidPeriods returns the usable periods by ascending start time: known
// themes that end after they start, one period per theme, none overlapping.
// Of conflicting periods the one that starts first is kept.
func (s FestiveThemeSetting) ValidPeriods() []FestiveThemePeriod {
	sorted := slices.Clone(s.Periods)
	slices.SortStableFunc(sorted, func(a, b FestiveThemePeriod) int {
		return cmp.Compare(a.StartTime, b.StartTime)
	})
	periods := make([]FestiveThemePeriod, 0, len(sorted))
	for _, period := range sorted {
		if !slices.Contains(FestiveThemes, period.Theme) || period.StartTime <= 0 || period.EndTime <= period.StartTime {
			continue
		}
		if slices.ContainsFunc(periods, func(kept FestiveThemePeriod) bool {
			return kept.Theme == period.Theme || kept.Overlaps(period)
		}) {
			continue
		}
		periods = append(periods, period)
	}
	return periods
}
