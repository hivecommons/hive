package hivenews

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Real pictures (hivecommons/hive#28915). While an edition is made, the
// pictures attached to the work behind a story are fetched, checked and copied
// next to the edition. The page only ever shows the copy, so an old edition
// keeps its pictures after the original is gone. No picture is added to an
// edition once it is published.

// Photo is the picture of a story: either a real picture from the work or
// an optional illustration made by an image model. Stored with the edition.
type Photo struct {
	// File is the copy's name in the edition's folder.
	File string `json:"file"`
	// Alt is the author's own text, or says which item the picture is from,
	// or states that it was made by a machine and by which model.
	Alt  string `json:"alt"`
	Repo string `json:"repo,omitempty"`
	// Number is the item the picture is from.
	Number int `json:"number,omitempty"`
	// Day is the edition whose folder holds the copy. It is empty in a stored
	// edition, which is its own day, and set where a copy is shown outside
	// its edition: on a feed card or in an on-demand edition.
	Day string `json:"day,omitempty"`
	// Generated is true when the picture was made by an image model (#28916).
	Generated bool `json:"generated,omitempty"`
	// Model names the image model that made the picture when Generated is true.
	Model string `json:"model,omitempty"`
}

// borrowLookback is how many editions an on-demand edition looks through for
// copies it can show.
const borrowLookback = 60

// Borrow gives the stories of an edition that is not stored (an on-demand one)
// the copies already kept for the same items by stored editions. Nothing is
// fetched, so a reader's request never reaches the code host.
func (s *Store) Borrow(e *Edition) {
	if e == nil || len(e.Stories) == 0 {
		return
	}
	archive, err := s.Archive()
	if err != nil {
		return
	}
	// Items of the window are told in editions of the days around it.
	from := e.Start.UTC().AddDate(0, 0, -2).Format(DateLayout)
	if len(archive) > borrowLookback {
		archive = archive[:borrowLookback]
	}
	stories := append([]Story(nil), e.Stories...)
	for _, line := range archive {
		if line.Date < from {
			break
		}
		stored, err := s.Get(line.Date)
		if err != nil {
			continue
		}
		for _, sp := range stored.Stories {
			if sp.Photo == nil {
				continue
			}
			for i := range stories {
				if stories[i].Photo == nil && hasItem(stories[i], sp.Photo.Repo, sp.Photo.Number) {
					p := *sp.Photo
					p.Day = line.Date
					stories[i].Photo = &p
				}
			}
		}
	}
	e.Stories = stories
}

func hasItem(s Story, repo string, number int) bool {
	return slices.ContainsFunc(s.Items, func(it Item) bool { return it.Number == number && strings.EqualFold(it.Repo, repo) })
}

// ImageLimits are the owner's bounds on the copies. A zero PerEdition turns
// real pictures off.
type ImageLimits struct {
	// MaxBytes is the largest one picture may be.
	MaxBytes int64
	// PerEdition is how many pictures one edition keeps.
	PerEdition int
	// TotalBytes is the space all copies of all editions may use.
	TotalBytes int64
}

// ImageRef is one picture an item carries.
type ImageRef struct{ URL, Alt string }

// ImageSource is where pictures come from. List says which pictures an item
// carries, and only names ones the code host itself serves. Get downloads one
// and fails with ErrImageTooLarge past max bytes.
type ImageSource struct {
	List func(ctx context.Context, repo string, number int) ([]ImageRef, error)
	Get  func(ctx context.Context, url string, max int64) ([]byte, error)
}

// Reasons a picture is not kept.
var (
	ErrImageTooLarge = errors.New("the picture is too large")
	ErrImageType     = errors.New("the file is not a png, jpeg, gif or webp picture")
)

// ImageFileName matches the name of a stored copy, and nothing else.
var ImageFileName = regexp.MustCompile(`^[0-9a-f]{32}\.(png|jpg|gif|webp)$`)

// ImageType tells a picture's type from its content, never from its name or
// the type a server claimed. SVG, which can carry script, is not accepted.
func ImageType(data []byte) (ext, mime string, err error) {
	switch {
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return "png", "image/png", nil
	case bytes.HasPrefix(data, []byte{0xFF, 0xD8, 0xFF}):
		return "jpg", "image/jpeg", nil
	case bytes.HasPrefix(data, []byte("GIF87a")), bytes.HasPrefix(data, []byte("GIF89a")):
		return "gif", "image/gif", nil
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "webp", "image/webp", nil
	}
	return "", "", ErrImageType
}

// MIME is the type served for a stored copy's name.
func MIME(file string) string {
	switch file[len(file)-3:] {
	case "png":
		return "image/png"
	case "jpg":
		return "image/jpeg"
	case "gif":
		return "image/gif"
	}
	return "image/webp"
}

const (
	maxRefsPerItem = 3
	getTimeout     = 20 * time.Second
)

// Attach gives stories their real pictures, before the edition is stored.
// Whatever fails, a story simply keeps its drawn picture. repos says which
// repositories are private: a private item's picture is used only in a
// private story, the rule private text follows. It returns how many
// pictures were kept.
func Attach(ctx context.Context, e *Edition, src ImageSource, st *Store, lim ImageLimits, repos []Repo) int {
	if src.List == nil || src.Get == nil || st == nil || lim.PerEdition <= 0 || lim.MaxBytes <= 0 {
		return 0
	}
	private := map[string]bool{}
	for _, r := range repos {
		private[r.Name] = r.Private
	}
	used, err := st.ImageBytes()
	if err != nil {
		return 0
	}
	kept := 0
	for i := range e.Stories {
		s := &e.Stories[i]
		if kept >= lim.PerEdition || ctx.Err() != nil {
			break
		}
	items:
		for _, it := range s.Items {
			if private[it.Repo] && !s.Private {
				continue
			}
			refs, err := src.List(ctx, it.Repo, it.Number)
			if err != nil {
				continue
			}
			for _, ref := range refs[:min(len(refs), maxRefsPerItem)] {
				data, err := src.Get(ctx, ref.URL, lim.MaxBytes)
				if err != nil || int64(len(data)) > lim.MaxBytes {
					continue
				}
				ext, _, err := ImageType(data)
				if err != nil || used+int64(len(data)) > lim.TotalBytes {
					continue
				}
				sum := sha256.Sum256(data)
				file := hex.EncodeToString(sum[:16]) + "." + ext
				if err := st.SaveImage(e.Date, file, data); err != nil {
					continue
				}
				used += int64(len(data))
				alt := ref.Alt
				if alt == "" {
					alt = fmt.Sprintf("A picture from %s #%d", it.Repo, it.Number)
				}
				s.Photo = &Photo{File: file, Alt: alt, Repo: it.Repo, Number: it.Number}
				kept++
				break items
			}
		}
	}
	return kept
}

// HTTPGet downloads a picture from addresses allow accepts, over https only.
// It sends no credential and follows a redirect only to an address allow
// accepts, so nothing leaves for another site.
func HTTPGet(allow func(*url.URL) bool) func(ctx context.Context, rawURL string, max int64) ([]byte, error) {
	return httpGet(http.DefaultTransport, allow)
}

func httpGet(rt http.RoundTripper, allow func(*url.URL) bool) func(ctx context.Context, rawURL string, max int64) ([]byte, error) {
	client := &http.Client{
		Transport: rt,
		Timeout:   getTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 3 || req.URL.Scheme != "https" || !allow(req.URL) {
				return errors.New("redirected away from the code host")
			}
			return nil
		},
	}
	return func(ctx context.Context, rawURL string, max int64) ([]byte, error) {
		u, err := url.Parse(rawURL)
		if err != nil || u.Scheme != "https" || !allow(u) {
			return nil, errors.New("not an address the code host serves")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("the picture answered %s", resp.Status)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
		if err != nil {
			return nil, err
		}
		if int64(len(data)) > max {
			return nil, ErrImageTooLarge
		}
		return data, nil
	}
}
