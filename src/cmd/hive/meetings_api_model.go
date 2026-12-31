package main

import (
	"net/http"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/meetings/betty"
	"github.com/hivecommons/hive/pkg/meetings/meetllm"
)

// meetingsAPIModel is the meetings model on an OpenAI-compatible endpoint or
// the Anthropic API, from the resolved meetings LLM settings: the backend
// switch every in-process route into the model shares, so a provider or
// CA-bundle fix is made once. It reports false when the backend is neither
// (an agent backend is not an in-process route) or the endpoint's CA bundle
// cannot be read, so the caller keeps its no-model path.
func meetingsAPIModel(llm config.ResolvedMeetingsLLM, mc meetllm.Config) (betty.MeetLLM, bool) {
	switch llm.Backend {
	case config.MeetingsLLMModeOpenAI:
		// A model gateway with a private CA (its ca_bundle) gets its own
		// client; one that cannot be built leaves this backend unusable,
		// never unverified.
		client, err := meetllm.HTTPClient(llm.CABundle)
		if err != nil {
			return betty.MeetLLM{}, false
		}
		mc.Endpoint, mc.Model, mc.APIKey = llm.Endpoint, llm.Model, llm.APIKey
		return betty.MeetLLM{Client: client, Config: mc}, true
	case config.MeetingsLLMModeAnthropic:
		mc.Provider, mc.Model, mc.APIKey = meetllm.ProviderAnthropic, llm.Model, llm.AnthropicKey
		return betty.MeetLLM{Client: &http.Client{}, Config: mc}, true
	}
	return betty.MeetLLM{}, false
}
