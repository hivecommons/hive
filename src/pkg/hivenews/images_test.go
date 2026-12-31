package hivenews

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

var (
	pngBytes = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1}, 40)...)
	svgBytes = []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
)

func photoEdition(private bool) Edition {
	return Edition{Date: "2026-12-30", Stories: []Story{{
		ID: "a", Private: private, Items: []Item{{Repo: "o/r", Number: 7, Title: "t"}},
	}}}
}

func source(data []byte, getErr error) ImageSource {
	return ImageSource{
		List: func(context.Context, string, int) ([]ImageRef, error) {
			return []ImageRef{{URL: "https://github.com/user-attachments/assets/x"}}, nil
		},
		Get: func(context.Context, string, int64) ([]byte, error) { return data, getErr },
	}
}

var roomy = ImageLimits{MaxBytes: 1 << 20, PerEdition: 3, TotalBytes: 1 << 24}

func TestAttachKeepsAPictureWithFallbackAlt(t *testing.T) {
	st := NewStore(t.TempDir())
	e := photoEdition(false)
	if n := Attach(context.Background(), &e, source(pngBytes, nil), st, roomy, []Repo{{Name: "o/r"}}); n != 1 {
		t.Fatalf("kept %d, want 1", n)
	}
	p := e.Stories[0].Photo
	if p == nil || !ImageFileName.MatchString(p.File) || !strings.HasSuffix(p.File, ".png") {
		t.Fatalf("photo = %+v", p)
	}
	if p.Alt != "A picture from o/r #7" {
		t.Fatalf("alt = %q", p.Alt)
	}
	if got, err := st.Image(e.Date, p.File); err != nil || !bytes.Equal(got, pngBytes) {
		t.Fatalf("copy not stored: %v", err)
	}
}

func TestAttachUsesTheAuthorsAlt(t *testing.T) {
	src := source(pngBytes, nil)
	src.List = func(context.Context, string, int) ([]ImageRef, error) {
		return []ImageRef{{URL: "https://github.com/user-attachments/assets/x", Alt: "the new menu"}}, nil
	}
	e := photoEdition(false)
	Attach(context.Background(), &e, src, NewStore(t.TempDir()), roomy, nil)
	if e.Stories[0].Photo == nil || e.Stories[0].Photo.Alt != "the new menu" {
		t.Fatalf("photo = %+v", e.Stories[0].Photo)
	}
}

func TestAttachRefusesWrongTypes(t *testing.T) {
	for name, data := range map[string][]byte{"svg": svgBytes, "html": []byte("<html></html>"), "empty": nil} {
		e := photoEdition(false)
		if n := Attach(context.Background(), &e, source(data, nil), NewStore(t.TempDir()), roomy, nil); n != 0 || e.Stories[0].Photo != nil {
			t.Errorf("%s was kept", name)
		}
	}
}

func TestAttachKeepsPrivateItemsOutOfPublicStories(t *testing.T) {
	e := photoEdition(false)
	if n := Attach(context.Background(), &e, source(pngBytes, nil), NewStore(t.TempDir()), roomy, []Repo{{Name: "o/r", Private: true}}); n != 0 {
		t.Fatalf("a private picture was used in a public story")
	}
	e = photoEdition(true)
	if n := Attach(context.Background(), &e, source(pngBytes, nil), NewStore(t.TempDir()), roomy, []Repo{{Name: "o/r", Private: true}}); n != 1 {
		t.Fatalf("a private story did not get its private picture")
	}
}

func TestAttachFallsBackOnAFailedDownload(t *testing.T) {
	e := photoEdition(false)
	if n := Attach(context.Background(), &e, source(nil, errors.New("down")), NewStore(t.TempDir()), roomy, nil); n != 0 || e.Stories[0].Photo != nil {
		t.Fatal("a failed download left a photo")
	}
}

func TestAttachLimits(t *testing.T) {
	big := append(append([]byte{}, pngBytes...), make([]byte, 100)...)
	e := photoEdition(false)
	if n := Attach(context.Background(), &e, source(big, nil), NewStore(t.TempDir()), ImageLimits{MaxBytes: 50, PerEdition: 3, TotalBytes: 1 << 20}, nil); n != 0 {
		t.Error("a picture over the size limit was kept")
	}
	if n := Attach(context.Background(), &e, source(pngBytes, nil), NewStore(t.TempDir()), ImageLimits{MaxBytes: 1 << 20, PerEdition: 3, TotalBytes: 10}, nil); n != 0 {
		t.Error("a picture over the total space was kept")
	}
	if n := Attach(context.Background(), &e, source(pngBytes, nil), NewStore(t.TempDir()), ImageLimits{MaxBytes: 1 << 20, PerEdition: 0, TotalBytes: 1 << 20}, nil); n != 0 {
		t.Error("pictures off still kept one")
	}
	// The total counts copies of earlier editions.
	st := NewStore(t.TempDir())
	if err := st.SaveImage("2026-12-29", strings.Repeat("a", 32)+".png", pngBytes); err != nil {
		t.Fatal(err)
	}
	if n := Attach(context.Background(), &e, source(append(pngBytes, 9), nil), st, ImageLimits{MaxBytes: 1 << 20, PerEdition: 3, TotalBytes: int64(len(pngBytes)) + 1}, nil); n != 0 {
		t.Error("earlier copies were not counted")
	}
	// The per-edition count.
	two := Edition{Date: "2026-12-30", Stories: []Story{
		{ID: "a", Items: []Item{{Repo: "o/r", Number: 1}}}, {ID: "b", Items: []Item{{Repo: "o/r", Number: 2}}}}}
	if n := Attach(context.Background(), &two, source(pngBytes, nil), NewStore(t.TempDir()), ImageLimits{MaxBytes: 1 << 20, PerEdition: 1, TotalBytes: 1 << 20}, nil); n != 1 || two.Stories[1].Photo != nil {
		t.Errorf("per-edition limit: kept %d", n)
	}
}

func TestStoreRejectsOddImageNames(t *testing.T) {
	st := NewStore(t.TempDir())
	for _, name := range []string{"../x.png", "a.png", strings.Repeat("a", 32) + ".svg"} {
		if st.SaveImage("2026-12-30", name, pngBytes) == nil {
			t.Errorf("%q saved", name)
		}
		if _, err := st.Image("2026-12-30", name); !errors.Is(err, ErrNotFound) {
			t.Errorf("%q read: %v", name, err)
		}
	}
}

func TestHTTPGet(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/big":
			_, _ = w.Write(make([]byte, 100))
		case "/gone":
			http.NotFound(w, r)
		case "/away":
			http.Redirect(w, r, "https://example.com/x", http.StatusFound)
		default:
			_, _ = w.Write(pngBytes)
		}
	}))
	defer srv.Close()
	host := func(u *url.URL) bool { return u.Host == strings.TrimPrefix(srv.URL, "https://") }
	get := httpGet(srv.Client().Transport, host)
	if _, err := get(context.Background(), srv.URL+"/ok", 1<<20); err != nil {
		t.Fatalf("ok: %v", err)
	}
	if _, err := get(context.Background(), srv.URL+"/big", 10); !errors.Is(err, ErrImageTooLarge) {
		t.Errorf("big: %v", err)
	}
	for _, p := range []string{"/gone", "/away"} {
		if _, err := get(context.Background(), srv.URL+p, 1<<20); err == nil {
			t.Errorf("%s did not fail", p)
		}
	}
	if _, err := get(context.Background(), "https://example.com/a.png", 1<<20); err == nil {
		t.Error("another site was fetched")
	}
	if _, err := get(context.Background(), "http://"+strings.TrimPrefix(srv.URL, "https://")+"/ok", 1<<20); err == nil {
		t.Error("plain http was fetched")
	}
}
