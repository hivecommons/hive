package dashboard

import "fmt"

// githubAvatarURL is the canonical browser-facing avatar URL for a GitHub
// login. The historical form, https://github.com/<login>.png, answered with a
// 302 to avatars.githubusercontent.com — a cross-origin redirect Safari and
// Chrome refuse for image loads ("Origin ... is not allowed by
// Access-Control-Allow-Origin"), which broke every contributor avatar on the
// dashboard, and for a login with no GitHub account (probe or synthetic hive
// identities such as a registration that never came from github.com) the
// redirect target 404ed on every load. The canonical CDN form serves the
// image directly, and serves a generated identicon rather than 404 for an
// unknown login, so both defect classes disappear. GitHub's own UI loads
// avatars from this host.
func githubAvatarURL(login string) string {
	return fmt.Sprintf("https://avatars.githubusercontent.com/%s", login)
}
