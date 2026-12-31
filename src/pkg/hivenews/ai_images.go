package hivenews

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Optional pictures made by an image model (hivecommons/hive#28916).
// Off by default because it sends story text to a model. Stories that draw on
// a private repository are never sent; customer records and meetings are never
// part of an edition and are never sent. Real pictures always take precedence;
// when the spending limit is reached or the call fails, the drawn SVG stands.

const (
	defaultImageCostUSD  = 0.04
	maxImageGenRespBytes = 16 << 20
	imageGenCallTimeout  = 45 * time.Second
)

// ImageModelSettings configures optional image-model pictures for one edition.
type ImageModelSettings struct {
	Enabled       bool
	Model         string
	SpendLimitUSD float64
	CostPerImage  float64
}

// ImageGenerator generates one picture for a public story's prompt and returns
// raw image bytes and the reported cost in USD (0 if the endpoint omits cost).
type ImageGenerator func(ctx context.Context, model, prompt string) (data []byte, costUSD float64, err error)

// ImagePrompt builds the prompt sent to an image model for a public story.
// Only the story's theme, headline, and summary are included.
func ImagePrompt(s Story) string {
	return fmt.Sprintf("Editorial newspaper illustration for a software project update (%s). Headline: %s. Summary: %s. Clean, modern, no text or words in the image.",
		themeOf(s.Theme).title, s.Headline, s.Summary)
}

// isPublicStory reports whether every repository the story draws on is
// explicitly known to be public. Any private or unknown repository returns false.
func isPublicStory(s Story, public map[string]bool) bool {
	if s.Private || (len(s.Repos) == 0 && len(s.Items) == 0) {
		return false
	}
	for _, r := range s.Repos {
		if !public[strings.ToLower(strings.TrimSpace(r))] {
			return false
		}
	}
	for _, it := range s.Items {
		if !public[strings.ToLower(strings.TrimSpace(it.Repo))] {
			return false
		}
	}
	return true
}

// AttachGenerated generates pictures for public stories that do not already
// have a real picture, respecting the edition's spending limit and image
// storage bounds. Whatever fails, the story keeps its drawn picture.
func AttachGenerated(ctx context.Context, e *Edition, gen ImageGenerator, st *Store, set ImageModelSettings, lim ImageLimits, repos []Repo) int {
	if !set.Enabled || gen == nil || st == nil || strings.TrimSpace(set.Model) == "" || set.SpendLimitUSD <= 0 {
		return 0
	}
	public := make(map[string]bool, len(repos))
	for _, r := range repos {
		public[strings.ToLower(strings.TrimSpace(r.Name))] = !r.Private
	}
	used, err := st.ImageBytes()
	if err != nil {
		return 0
	}
	estCost := set.CostPerImage
	if estCost <= 0 {
		estCost = defaultImageCostUSD
	}
	spent := 0.0
	kept := 0
	for i := range e.Stories {
		s := &e.Stories[i]
		if ctx.Err() != nil {
			break
		}
		if s.Photo != nil {
			continue
		}
		if !isPublicStory(*s, public) {
			continue
		}
		if spent+estCost > set.SpendLimitUSD+1e-9 {
			break
		}
		data, cost, err := gen(ctx, set.Model, ImagePrompt(*s))
		if cost > 0 {
			spent += cost
		} else if err == nil {
			spent += estCost
		}
		if err != nil {
			continue
		}
		if lim.MaxBytes > 0 && int64(len(data)) > lim.MaxBytes {
			continue
		}
		ext, _, err := ImageType(data)
		if err != nil {
			continue
		}
		if lim.TotalBytes > 0 && used+int64(len(data)) > lim.TotalBytes {
			continue
		}
		sum := sha256.Sum256(data)
		file := hex.EncodeToString(sum[:16]) + "." + ext
		if err := st.SaveImage(e.Date, file, data); err != nil {
			continue
		}
		used += int64(len(data))
		s.Photo = &Photo{
			File:      file,
			Alt:       fmt.Sprintf("Picture made by a machine (%s) for: %s", set.Model, s.Headline),
			Generated: true,
			Model:     set.Model,
		}
		kept++
	}
	return kept
}

// GenerateOpenAIImage calls an OpenAI-compatible /v1/images/generations
// endpoint to produce one image.
func GenerateOpenAIImage(ctx context.Context, client *http.Client, endpoint, apiKey, model, prompt string, fallbackCostUSD float64) ([]byte, float64, error) {
	base := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if base == "" {
		return nil, 0, errors.New("empty image generation endpoint")
	}
	genURL := base + "/v1/images/generations"
	if strings.HasSuffix(base, "/v1") {
		genURL = base + "/images/generations"
	}
	if client == nil {
		client = http.DefaultClient
	}
	callCtx, cancel := context.WithTimeout(ctx, imageGenCallTimeout)
	defer cancel()

	payload := map[string]any{
		"model":  model,
		"prompt": prompt,
		"n":      1,
		"size":   "1024x1024",
	}
	if strings.HasPrefix(strings.ToLower(model), "dall-e") {
		payload["response_format"] = "b64_json"
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, genURL, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxImageGenRespBytes+1))
	if err != nil {
		return nil, 0, err
	}
	if int64(len(raw)) > maxImageGenRespBytes {
		return nil, 0, ErrImageTooLarge
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, 0, fmt.Errorf("image model returned HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Data []struct {
			B64JSON string `json:"b64_json"`
			URL     string `json:"url"`
		} `json:"data"`
		Usage *struct {
			Cost float64 `json:"cost"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, 0, err
	}
	if len(parsed.Data) == 0 {
		return nil, 0, errors.New("image model returned no image data")
	}
	cost := fallbackCostUSD
	if parsed.Usage != nil && parsed.Usage.Cost > 0 {
		cost = parsed.Usage.Cost
	}
	if b64 := strings.TrimSpace(parsed.Data[0].B64JSON); b64 != "" {
		data, err := base64.StdEncoding.DecodeString(b64)
		return data, cost, err
	}
	if rawURL := strings.TrimSpace(parsed.Data[0].URL); rawURL != "" {
		epURL, epErr := url.Parse(base)
		get := httpGet(client.Transport, func(u *url.URL) bool {
			return epErr == nil && u != nil && strings.EqualFold(u.Host, epURL.Host)
		})
		data, err := get(callCtx, rawURL, maxImageGenRespBytes)
		return data, cost, err
	}
	return nil, cost, errors.New("image model returned neither b64_json nor url")
}
