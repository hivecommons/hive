package forge

import (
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
