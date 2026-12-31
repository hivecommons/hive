package forge

import (
	"context"
	"html"
	"net/url"
	"regexp"
	"strings"

	"github.com/hivecommons/hive/pkg/github"
)

// ImageRef is one picture an issue or change request carries: where it is
// and the text its author gave it (hivecommons/hive#28915).
type ImageRef struct {
	URL string `json:"url"`
	// Alt is the author's own description; empty when they gave none.
	Alt string `json:"alt,omitempty"`
}

// ItemImageReader lists the pictures attached to an issue or change request.
// Only pictures the forge itself hosts are listed: an image linked from
// another site is never returned, so it is never fetched.
type ItemImageReader interface {
	ItemImages(ctx context.Context, repo string, number int) ([]ImageRef, error)
}

var (
	markdownImage = regexp.MustCompile(`!\[([^\]]*)\]\(\s*<?([^)\s>]+)>?(?:\s+"[^"]*")?\s*\)`)
	htmlImage     = regexp.MustCompile(`(?is)<img\b[^>]*>`)
	htmlAttr      = regexp.MustCompile(`(?is)\b(src|alt)\s*=\s*(?:"([^"]*)"|'([^']*)')`)
)

// maxItemImages bounds how many pictures one item can offer.
const maxItemImages = 8

// ExtractImages finds the pictures a markdown body shows, in order, and keeps
// those whose address host accepts. Addresses that are not https are dropped.
func ExtractImages(body string, host func(*url.URL) bool) []ImageRef {
	type found struct {
		pos int
		ref ImageRef
	}
	var all []found
	for _, m := range markdownImage.FindAllStringSubmatchIndex(body, -1) {
		all = append(all, found{m[0], ImageRef{URL: body[m[4]:m[5]], Alt: body[m[2]:m[3]]}})
	}
	for _, m := range htmlImage.FindAllStringIndex(body, -1) {
		var ref ImageRef
		for _, a := range htmlAttr.FindAllStringSubmatch(body[m[0]:m[1]], -1) {
			v := a[2] + a[3]
			if strings.EqualFold(a[1], "src") {
				ref.URL = v
			} else {
				ref.Alt = v
			}
		}
		if ref.URL != "" {
			all = append(all, found{m[0], ref})
		}
	}
	// Document order, whichever syntax a picture used.
	for i := 1; i < len(all); i++ {
		for j := i; j > 0 && all[j].pos < all[j-1].pos; j-- {
			all[j], all[j-1] = all[j-1], all[j]
		}
	}
	var out []ImageRef
	for _, f := range all {
		u, err := url.Parse(html.UnescapeString(strings.TrimSpace(f.ref.URL)))
		if err != nil || u.Scheme != "https" || u.User != nil || !host(u) {
			continue
		}
		out = append(out, ImageRef{URL: u.String(), Alt: strings.Join(strings.Fields(html.UnescapeString(f.ref.Alt)), " ")})
		if len(out) == maxItemImages {
			break
		}
	}
	return out
}

// GitHubImageHost accepts the addresses GitHub serves attachments from.
func GitHubImageHost(u *url.URL) bool {
	if !httpsPort(u) {
		return false
	}
	h := strings.ToLower(u.Hostname())
	switch {
	case h == "github.com":
		return strings.HasPrefix(u.Path, "/user-attachments/")
	case h == "user-images.githubusercontent.com", h == "private-user-images.githubusercontent.com":
		return true
	}
	return false
}

// GitHubImageDownloadHost accepts the addresses GitHub sends an attachment
// download to: its own storage hosts, reached by a redirect from a listed
// address.
func GitHubImageDownloadHost(u *url.URL) bool {
	if !httpsPort(u) {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "objects.githubusercontent.com" || h == "private-user-images.githubusercontent.com"
}

// GitHubImageFetchHost accepts every address a picture may be downloaded
// from: the listed ones and where they redirect to.
func GitHubImageFetchHost(u *url.URL) bool {
	return GitHubImageHost(u) || GitHubImageDownloadHost(u)
}

// httpsPort reports whether u names no port, or the https one. The host
// checks use Hostname, which leaves the port out.
func httpsPort(u *url.URL) bool {
	p := u.Port()
	return p == "" || p == "443"
}

type gitHubItemImages struct{ client *github.Client }

// NewGitHubItemImageReader reads an item's pictures from its GitHub body. The
// issues endpoint answers for pull requests too.
func NewGitHubItemImageReader(client *github.Client) ItemImageReader {
	return gitHubItemImages{client: client}
}

func (g gitHubItemImages) ItemImages(ctx context.Context, repo string, number int) ([]ImageRef, error) {
	snap, err := g.client.ReadIssueSnapshot(ctx, repo, number)
	if err != nil {
		return nil, err
	}
	return ExtractImages(snap.Body, GitHubImageHost), nil
}
