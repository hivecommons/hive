package dashboard

// modelPreferenceSuggestion is where the hive's own stats would put one model.
// It is shown to the owner and never used to hand out work. Group 1 is the
// most preferred; 0 is a model in no group.
type modelPreferenceSuggestion struct {
	Model              string  `json:"model"`
	CurrentGroup       int     `json:"current_group"`
	SuggestedGroup     int     `json:"suggested_group"`
	Score              float64 `json:"score"`
	ScoreWithoutRework float64 `json:"score_without_rework"`
	MergedPRs          int     `json:"merged_prs"`
	Contributors       int     `json:"contributors"`
	Runs               int     `json:"runs"`
	Reason             string  `json:"reason"`
}

func suggestModelPreference([]contributeEffectiveModelRow, []string) []modelPreferenceSuggestion {
	return nil
}
