package forge

import (
	"net/url"
	"reflect"
	"testing"
)

func TestExtractImagesKeepsOnlyTheForgesOwnHosts(t *testing.T) {
	body := "Before ![the menu](https://github.com/user-attachments/assets/aaa) and " +
		`<img width="2" alt="a  chart" src="https://private-user-images.githubusercontent.com/1/b.png?jwt=x"> ` +
		"![elsewhere](https://example.com/c.png) ![plain](http://github.com/user-attachments/assets/d) " +
		"![github but not an attachment](https://github.com/o/r/raw/main/e.png) ![](https://user-images.githubusercontent.com/f.png)"
	got := ExtractImages(body, GitHubImageHost)
	want := []ImageRef{
		{URL: "https://github.com/user-attachments/assets/aaa", Alt: "the menu"},
		{URL: "https://private-user-images.githubusercontent.com/1/b.png?jwt=x", Alt: "a chart"},
		{URL: "https://user-images.githubusercontent.com/f.png"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestGitHubImageHostsRefuseOtherPorts(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://github.com/user-attachments/assets/a":           true,
		"https://github.com:443/user-attachments/assets/a":       true,
		"https://github.com:8443/user-attachments/assets/a":      false,
		"https://user-images.githubusercontent.com:22/f.png":     false,
		"https://objects.githubusercontent.com/x":                true,
		"https://objects.githubusercontent.com:9000/x":           false,
		"https://private-user-images.githubusercontent.com:81/x": false,
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := GitHubImageFetchHost(u); got != want {
			t.Errorf("%s: fetch host = %v, want %v", raw, got, want)
		}
	}
	u, _ := url.Parse("https://objects.githubusercontent.com/x")
	if GitHubImageHost(u) {
		t.Error("a download host is not a listed address")
	}
}
