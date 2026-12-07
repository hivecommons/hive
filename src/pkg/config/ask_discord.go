package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/crux/keystore"
)

// Ask on Discord (#22099): a Discord front-end for the same server-side ask
// path the dashboard panel uses. It runs inside the hive process, so the bot
// token is a keystore-sealed file like every other dashboard-written secret,
// and answers go through the hive's own Ask (direct, or the hub relay in hub
// mode). It is OFF by default and needs Ask itself on; with it off the hive
// opens no Discord connection and reads nothing.
const (
	// EnvAskDiscordEnabled overrides ask.discord.enabled.
	EnvAskDiscordEnabled = "HIVE_ASK_DISCORD_ENABLED"
	// EnvAskDiscordChannelIDs is a comma-separated list overriding
	// ask.discord.channel_ids.
	EnvAskDiscordChannelIDs = "HIVE_ASK_DISCORD_CHANNEL_IDS"
	// EnvAskDiscordBotTokenFile overrides ask.discord.bot_token_file. It
	// names a FILE; there is deliberately no env var that holds the token.
	EnvAskDiscordBotTokenFile = "HIVE_ASK_DISCORD_BOT_TOKEN_FILE" // #nosec G101 -- the env var name, not a credential
	// EnvAskDiscordEscalationChannelID overrides
	// ask.discord.escalation_channel_id.
	EnvAskDiscordEscalationChannelID = "HIVE_ASK_DISCORD_ESCALATION_CHANNEL_ID"
	// EnvAskDiscordChannelPerHour overrides ask.discord.channel_per_hour.
	EnvAskDiscordChannelPerHour = "HIVE_ASK_DISCORD_CHANNEL_PER_HOUR"

	// DefaultAskDiscordBotTokenFile is the keystore-sealed secret file the
	// dashboard writes, mirroring meetings_docs_kapa_api_key.
	DefaultAskDiscordBotTokenFile = WritableSecretsDir + "/ask_discord_bot_token"
	// DefaultAskDiscordChannelPerHour caps answered questions per watched
	// channel (a forum post's thread counts against its forum) per hour.
	DefaultAskDiscordChannelPerHour = 30
)

// discordSnowflakePattern bounds a Discord id: decimal, 17 to 20 digits.
var discordSnowflakePattern = regexp.MustCompile(`^[0-9]{17,20}$`)

// AskDiscordConfig is ask.discord.
type AskDiscordConfig struct {
	// Enabled is the switch; nil and false are off.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// ChannelIDs are the watched text or forum channels. Threads under them
	// (forum posts included) are watched too.
	ChannelIDs []string `yaml:"channel_ids,omitempty" json:"channel_ids,omitempty"`
	// BotTokenFile is a keystore-sealed file under the allowed secret dirs.
	// Empty means DefaultAskDiscordBotTokenFile.
	BotTokenFile string `yaml:"bot_token_file,omitempty" json:"bot_token_file,omitempty"`
	// EscalationChannelID, when set, receives a link to every question the
	// docs did not answer, so maintainers see it.
	EscalationChannelID string `yaml:"escalation_channel_id,omitempty" json:"escalation_channel_id,omitempty"`
	// ChannelPerHour overrides DefaultAskDiscordChannelPerHour; zero keeps it.
	ChannelPerHour int `yaml:"channel_per_hour,omitempty" json:"channel_per_hour,omitempty"`
}

// AskDiscordSettings is the resolved ask.discord block. It never carries the
// token; LoadAskDiscordBotToken reads it at the point of use.
type AskDiscordSettings struct {
	// Requested is the switch as set; Enabled is whether it is also fully
	// configured. Ask itself must be on too, which the caller checks.
	Requested           bool
	Enabled             bool
	ChannelIDs          []string
	BotTokenFile        string
	EscalationChannelID string
	ChannelPerHour      int
	// Problem names, without values, why a requested front-end stays off.
	Problem string
}

// AskDiscordSettings resolves ask.discord with the process env.
func (c *Config) AskDiscordSettings() AskDiscordSettings {
	if c == nil {
		return ResolveAskDiscord(AskDiscordConfig{}, os.Getenv)
	}
	return ResolveAskDiscord(c.Ask.Discord, os.Getenv)
}

// ResolveAskDiscord applies env overrides (env wins) and defaults. getenv is
// os.Getenv in production; nil reads no env.
func ResolveAskDiscord(c AskDiscordConfig, getenv func(string) string) AskDiscordSettings {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	s := AskDiscordSettings{
		BotTokenFile:        strings.TrimSpace(c.BotTokenFile),
		EscalationChannelID: strings.TrimSpace(c.EscalationChannelID),
		ChannelPerHour:      DefaultAskDiscordChannelPerHour,
	}
	if c.Enabled != nil {
		s.Requested = *c.Enabled
	}
	if v, ok := askBoolEnv(getenv(EnvAskDiscordEnabled)); ok {
		s.Requested = v
	}
	channels := c.ChannelIDs
	if v := strings.TrimSpace(getenv(EnvAskDiscordChannelIDs)); v != "" {
		channels = strings.Split(v, ",")
	}
	seen := map[string]bool{}
	for _, id := range channels {
		if id = strings.TrimSpace(id); id != "" && !seen[id] {
			seen[id] = true
			s.ChannelIDs = append(s.ChannelIDs, id)
		}
	}
	if v := strings.TrimSpace(getenv(EnvAskDiscordBotTokenFile)); v != "" {
		s.BotTokenFile = v
	}
	if s.BotTokenFile == "" {
		s.BotTokenFile = DefaultAskDiscordBotTokenFile
	}
	if v := strings.TrimSpace(getenv(EnvAskDiscordEscalationChannelID)); v != "" {
		s.EscalationChannelID = v
	}
	if n, err := strconv.Atoi(strings.TrimSpace(getenv(EnvAskDiscordChannelPerHour))); err == nil && n > 0 {
		s.ChannelPerHour = n
	} else if c.ChannelPerHour > 0 {
		s.ChannelPerHour = c.ChannelPerHour
	}
	if !s.Requested {
		return s
	}
	s.Problem = s.configProblem()
	s.Enabled = s.Problem == ""
	return s
}

func (s AskDiscordSettings) configProblem() string {
	if len(s.ChannelIDs) == 0 {
		return "ask.discord.channel_ids is not set"
	}
	for _, id := range s.ChannelIDs {
		if !discordSnowflakePattern.MatchString(id) {
			return "ask.discord.channel_ids holds a value that is not a Discord channel id"
		}
	}
	if s.EscalationChannelID != "" && !discordSnowflakePattern.MatchString(s.EscalationChannelID) {
		return "ask.discord.escalation_channel_id is not a Discord channel id"
	}
	if !SecretFilePathAllowed(s.BotTokenFile) {
		return "ask.discord.bot_token_file is outside the allowed secret dirs (" + strings.Join(SecretFileRoots(), ", ") + ")"
	}
	return ""
}

// errAskDiscordTokenUnavailable never carries the token.
var errAskDiscordTokenUnavailable = errors.New("ask discord bot token unavailable")

// LoadAskDiscordBotToken reads the bot token through the keystore, refusing
// any path outside the allowed secret dirs. The error never contains the
// token.
func LoadAskDiscordBotToken(ctx context.Context, path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" || !SecretFilePathAllowed(path) {
		return "", errAskDiscordTokenUnavailable
	}
	v, err := keystore.ReadString(ctx, path)
	if err != nil {
		return "", fmt.Errorf("%w: read failed", errAskDiscordTokenUnavailable)
	}
	token := strings.TrimSpace(v)
	if token == "" {
		return "", fmt.Errorf("%w: empty", errAskDiscordTokenUnavailable)
	}
	return token, nil
}
