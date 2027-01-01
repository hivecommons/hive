package github

import (
	gh "github.com/google/go-github/v72/github"
)

// collectPages walks a paginated go-github list call and keeps the items
// that keep() accepts, in the order the API returned them.
func collectPages[P any, T any](
	list func(opts *gh.ListOptions) ([]P, *gh.Response, error),
	keep func(P) (T, bool),
) ([]T, error) {
	return collectPagesLimit(list, keep, 0)
}

func collectPagesLimit[P any, T any](
	list func(opts *gh.ListOptions) ([]P, *gh.Response, error),
	keep func(P) (T, bool),
	maxPages int,
) ([]T, error) {
	opts := &gh.ListOptions{PerPage: 100}
	var out []T
	for pageNumber := 1; ; pageNumber++ {
		page, resp, err := list(opts)
		if err != nil {
			return nil, err
		}
		for _, p := range page {
			if v, ok := keep(p); ok {
				out = append(out, v)
			}
		}
		if resp == nil || resp.NextPage == 0 || pageNumber == maxPages {
			return out, nil
		}
		opts.Page = resp.NextPage
	}
}
