package proverlap

import "sort"

// SharedFile is one path that more than one of a set of heads changes.
type SharedFile struct {
	Path string `json:"path"`
	// PRs are the pull requests that change it, lowest number first.
	PRs []int `json:"prs"`
}

// SharedFiles lists the paths that at least two of heads change, the path
// most pull requests change first and then by path. It reads the stored file
// lists only; a head whose list was cut short may share more than is listed.
func SharedFiles(heads []Head) []SharedFile {
	by := map[string]map[int]bool{}
	for _, h := range heads {
		for _, f := range h.Files {
			if f.Path == "" {
				continue
			}
			if by[f.Path] == nil {
				by[f.Path] = map[int]bool{}
			}
			by[f.Path][h.Number] = true
		}
	}
	var out []SharedFile
	for path, prs := range by {
		if len(prs) < 2 {
			continue
		}
		sf := SharedFile{Path: path}
		for n := range prs {
			sf.PRs = append(sf.PRs, n)
		}
		sort.Ints(sf.PRs)
		out = append(out, sf)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i].PRs) != len(out[j].PRs) {
			return len(out[i].PRs) > len(out[j].PRs)
		}
		return out[i].Path < out[j].Path
	})
	return out
}
