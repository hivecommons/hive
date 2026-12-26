package config

// ModelPreferenceRank is a stub: every model ranks the same.
func ModelPreferenceRank(string, []string) int { return 0 }

// NormalizeContributeModelPreference is a stub: it checks nothing.
func NormalizeContributeModelPreference(groups []string) ([]string, error) { return groups, nil }
