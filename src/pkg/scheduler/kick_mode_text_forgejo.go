package scheduler

// ForgejoWorkSourceRule returns the work-source seam a Forgejo-only hive's
// kick carries (governorWorkSourceRuleForgejo). It exists so cmd/hive can
// test the text against the forge relays that serve what it names
// (hivecommons/hive#20321).
func ForgejoWorkSourceRule() string { return governorWorkSourceRuleForgejo }
