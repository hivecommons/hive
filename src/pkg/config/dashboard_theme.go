package config

import dashboardtheme "github.com/hivecommons/hive/pkg/dashboard/theme"

type DashboardTheme = dashboardtheme.Theme
type DashboardThemeOverrides = dashboardtheme.Overrides

// DashboardThemeCustomID is the dashboard.theme value that selects the
// operator palette supplied entirely by theme_overrides.
const DashboardThemeCustomID = dashboardtheme.CustomID

func DashboardThemeCatalog() []DashboardTheme { return dashboardtheme.Catalog() }
func DashboardThemeBuiltin(id string) (DashboardTheme, bool) {
	return dashboardtheme.Builtin(id)
}
func DashboardThemeEffective(d DashboardConfig) (DashboardTheme, error) {
	// dashboard.skin wins over dashboard.theme when it names something the
	// config itself can resolve: a built-in hive/<id> or local/overrides
	// (the operator palette). An installed-skin reference is resolved
	// against the library by the dashboard, which knows it; here the theme
	// selection stays the honest fallback.
	if id, ok := DashboardSkinBuiltinThemeID(d.Skin); ok {
		return dashboardtheme.Effective(id, d.ThemeOverrides)
	}
	return dashboardtheme.Effective(d.Theme, d.ThemeOverrides)
}
func DashboardThemeCSS(th DashboardTheme) (string, error) { return dashboardtheme.CSS(th) }
func DashboardThemePreviewCSS(th DashboardTheme) (string, error) {
	return dashboardtheme.PreviewCSS(th)
}
func DashboardThemeETag(th DashboardTheme) (string, error) { return dashboardtheme.ETag(th) }
func DashboardThemePreviewETag(th DashboardTheme) (string, error) {
	return dashboardtheme.PreviewETag(th)
}
func DefaultDashboardThemeID() string            { return dashboardtheme.DefaultDarkID }
func CanonicalDashboardThemeID(id string) string { return dashboardtheme.CanonicalID(id) }
