package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/hivecommons/hive/crux/keystore"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Inbound issue intake (hivecommons/hive#25186): an operator files a GitHub
// issue by typing an idea into a chat channel. The intake core is
// transport-agnostic (pkg/issueintake); this block configures the Discord
// transport, which reuses the gateway client the Ask front-end runs on
// (pkg/discord). It is OFF by default: an absent block opens no Discord
// connection and reads nothing.
const (
	// EnvIntakeDiscordEnabled overrides intake.discord.enabled.
	EnvIntakeDiscordEnabled = "HIVE_INTAKE_DISCORD_ENABLED"
	// EnvIntakeDiscordOperators is a comma-separated list overriding
	// intake.discord.operators.
	EnvIntakeDiscordOperators = "HIVE_INTAKE_DISCORD_OPERATORS"
	// EnvIntakeDiscordBotTokenFile overrides intake.discord.bot_token_file.
	// It names a FILE; there is deliberately no env var that holds the token.
	EnvIntakeDiscordBotTokenFile = "HIVE_INTAKE_DISCORD_BOT_TOKEN_FILE" // #nosec G101 -- the env var name, not a credential

	// DefaultIntakeDiscordBotTokenFile is the keystore-sealed secret file the
	// dashboard writes, mirroring ask_discord_bot_token.
	DefaultIntakeDiscordBotTokenFile = WritableSecretsDir + "/intake_discord_bot_token"
	// DefaultIntakeStoreFile is the filed-message ledger, which makes a
	// retried delivery a no-op. It is transport-shared and holds no secrets.
	DefaultIntakeStoreFile = "/data/intake/ledger.json"
	// DefaultIntakeTitlePrefix is the type indicator prepended to a title
	// that carries none of its own: the change-kind emoji every hive issue
	// title convention uses.
	DefaultIntakeTitlePrefix = "✨"
)

// IntakeConfig is intake.
type IntakeConfig struct {
	// Discord is the Discord transport. Off unless enabled.
	Discord IntakeDiscordConfig `yaml:"discord,omitempty" json:"discord,omitempty"`
}

// IntakeDiscordConfig is intake.discord.
type IntakeDiscordConfig struct {
	// Enabled is the switch; nil and false are off.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// BotTokenFile is a keystore-sealed file under the allowed secret dirs.
	// Empty means DefaultIntakeDiscordBotTokenFile.
	BotTokenFile string `yaml:"bot_token_file,omitempty" json:"bot_token_file,omitempty"`
	// Operators is the allowlist of Discord user IDs permitted to file an
	// issue. SECURITY: without it, anyone who can post in a bound channel
	// could open issues in the hive's name, so when it is empty the intake
	// is DISABLED (fail closed). Entries are bare user IDs; every entry is
	// equally trusted to file.
	Operators []string `yaml:"operators,omitempty" json:"operators,omitempty"`
	// Channels binds each watched channel to where its messages file. One
	// entry per channel; a message in a bound channel needs no syntax to
	// choose the repo.
	Channels []IntakeChannelBinding `yaml:"channels,omitempty" json:"channels,omitempty"`
	// Labels is the label set a filed issue carries, so the hive's own
	// queue admits it at once instead of parking it as untriaged. Empty
	// means the default set: triage/accepted, help wanted and the fresh
	// stage label.
	Labels []string `yaml:"labels,omitempty" json:"labels,omitempty"`
	// TitlePrefix is the type indicator a title without one gets. Empty
	// means DefaultIntakeTitlePrefix.
	TitlePrefix string `yaml:"title_prefix,omitempty" json:"title_prefix,omitempty"`
	// StoreFile is the filed-message ledger. Empty means
	// DefaultIntakeStoreFile.
	StoreFile string `yaml:"store_file,omitempty" json:"store_file,omitempty"`
}

// IntakeChannelBinding is one intake.discord.channels entry.
type IntakeChannelBinding struct {
	// ChannelID is the Discord channel whose messages file issues. A thread
	// under it is not the channel: only top-level messages in ChannelID
	// file, so follow-up discussion inside a filing thread never files.
	ChannelID string `yaml:"channel_id" json:"channel_id"`
	// Repo is the repository messages in this channel file into:
	// "owner/name", or a bare name (the hive org is the default owner).
	// Exactly one of Repo and Project must be set.
	Repo string `yaml:"repo,omitempty" json:"repo,omitempty"`
	// Project binds the channel to the hive's project: messages file into
	// the repo the project names (project.primary_repo) and the issue body
	// records the project. Exactly one of Repo and Project must be set.
	Project *bool `yaml:"project,omitempty" json:"project,omitempty"`
	// Labels overrides intake.discord.labels for this channel only.
	Labels []string `yaml:"labels,omitempty" json:"labels,omitempty"`
	// AllMessages files every operator message in the channel, not only the
	// ones that mention the bot. It needs the Message Content intent
	// enabled for the Discord application, and a channel dedicated to
	// intake: every operator message in it becomes an issue. Off by
	// default, which works with the unprivileged intents alone.
	AllMessages *bool `yaml:"all_messages,omitempty" json:"all_messages,omitempty"`
	// ProjectName is RESOLVED, not configured: a Project binding carries
	// the hive project's name here so the issue body can record it. Empty
	// for a direct repo binding.
	ProjectName string `yaml:"-" json:"-"`
}

// IntakeDiscordSettings is the resolved intake.discord block. It never
// carries the token; LoadIntakeDiscordBotToken reads it at the point of use.
type IntakeDiscordSettings struct {
	// Requested is the switch as set; Enabled is whether it is also fully
	// configured. The GitHub writer must exist too, which the caller checks.
	Requested bool
	Enabled   bool
	// Problem names why a requested intake stays off, without values: the
	// missing key, not its content.
	Problem      string
	BotTokenFile string
	Operators    []string
	// Channels with Repo and ProjectName resolved: a Project binding has
	// Repo filled from the project's primary repo and ProjectName set.
	Channels    []IntakeChannelBinding
	ProjectName string
	Labels      []string
	TitlePrefix string
	StoreFile   string
}

// IntakeDiscordSettings resolves intake.discord with the process env and
// the hive's project block.
func (c *Config) IntakeDiscordSettings() IntakeDiscordSettings {
	if c == nil {
		return ResolveIntakeDiscord(IntakeDiscordConfig{}, nil, os.Getenv)
	}
	return ResolveIntakeDiscord(c.Intake.Discord, &c.Project, os.Getenv)
}

// ResolveIntakeDiscord applies env overrides (env wins) and defaults.
// getenv is os.Getenv in production; nil reads no env. project may be nil
// (a hive with no project block: only direct repo bindings work).
func ResolveIntakeDiscord(c IntakeDiscordConfig, project *ProjectConfig, getenv func(string) string) IntakeDiscordSettings {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	s := IntakeDiscordSettings{
		BotTokenFile: strings.TrimSpace(c.BotTokenFile),
		TitlePrefix:  strings.TrimSpace(c.TitlePrefix),
		StoreFile:    strings.TrimSpace(c.StoreFile),
	}
	if c.Enabled != nil {
		s.Requested = *c.Enabled
	}
	if v, ok := askBoolEnv(getenv(EnvIntakeDiscordEnabled)); ok {
		s.Requested = v
	}
	operators := c.Operators
	if v := strings.TrimSpace(getenv(EnvIntakeDiscordOperators)); v != "" {
		operators = strings.Split(v, ",")
	}
	seenOp := map[string]bool{}
	for _, id := range operators {
		if id = strings.TrimSpace(id); id != "" && !seenOp[id] {
			seenOp[id] = true
			s.Operators = append(s.Operators, id)
		}
	}
	if v := strings.TrimSpace(getenv(EnvIntakeDiscordBotTokenFile)); v != "" {
		s.BotTokenFile = v
	}
	if s.BotTokenFile == "" {
		s.BotTokenFile = DefaultIntakeDiscordBotTokenFile
	}
	if s.StoreFile == "" {
		s.StoreFile = DefaultIntakeStoreFile
	}
	if s.TitlePrefix == "" {
		s.TitlePrefix = DefaultIntakeTitlePrefix
	}
	s.Labels = intakeLabelList(c.Labels)
	if project != nil {
		s.ProjectName = strings.TrimSpace(project.Name)
	}
	s.Channels = append([]IntakeChannelBinding(nil), c.Channels...)
	if !s.Requested {
		return s
	}
	s.Problem = s.configProblem(project)
	s.Enabled = s.Problem == ""
	return s
}

// intakeDefaultLabels is the label set a fresh owner-filed issue carries in
// this hive's own practice: the acceptance label, the advertisement label
// and the fresh stage label the scanner picks work from, spelled by the
// stage table (pkg/stagelabels owns the family).
var intakeDefaultLabels = []string{"triage/accepted", "help wanted", stagelabels.Actionable.Label()}

func intakeLabelList(labels []string) []string {
	if len(labels) == 0 {
		return append([]string(nil), intakeDefaultLabels...)
	}
	out := make([]string, 0, len(labels))
	seen := map[string]bool{}
	for _, l := range labels {
		if l = strings.TrimSpace(l); l != "" && !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	if len(out) == 0 {
		return append([]string(nil), intakeDefaultLabels...)
	}
	return out
}

// configProblem validates the resolved block, naming the missing key. A
// Project binding is resolved here, so the caller receives Repo filled.
func (s *IntakeDiscordSettings) configProblem(project *ProjectConfig) string {
	if len(s.Operators) == 0 {
		return "intake.discord.operators is not set: no Discord user may file, so the intake stays off"
	}
	for _, id := range s.Operators {
		if !discordSnowflakePattern.MatchString(id) {
			return "intake.discord.operators holds a value that is not a Discord user id"
		}
	}
	if len(s.Channels) == 0 {
		return "intake.discord.channels is not set: no channel is bound, so nothing would file"
	}
	for i := range s.Channels {
		ch := &s.Channels[i]
		ch.ChannelID = strings.TrimSpace(ch.ChannelID)
		if !discordSnowflakePattern.MatchString(ch.ChannelID) {
			return fmt.Sprintf("intake.discord.channels[%d].channel_id is not a Discord channel id", i)
		}
		ch.Repo = strings.TrimSpace(ch.Repo)
		if ch.Repo == "" && ch.Project == nil {
			return fmt.Sprintf("intake.discord.channels[%d] sets neither repo nor project: every channel needs a filing target", i)
		}
		if ch.Repo != "" && ch.Project != nil && *ch.Project {
			return fmt.Sprintf("intake.discord.channels[%d] sets both repo and project: pick one", i)
		}
		if ch.Repo != "" && !intakeRepoShape(ch.Repo) {
			return fmt.Sprintf("intake.discord.channels[%d].repo is not a repository name (owner/name or a bare name)", i)
		}
		if ch.Project != nil && *ch.Project {
			if project == nil || strings.TrimSpace(project.PrimaryRepo) == "" {
				return fmt.Sprintf("intake.discord.channels[%d].project is set but project.primary_repo is not: bind the channel to a repo instead", i)
			}
			ch.Repo = strings.TrimSpace(project.PrimaryRepo)
			ch.ProjectName = s.ProjectName
		}
		if ch.Labels != nil {
			ch.Labels = intakeLabelList(ch.Labels)
		}
	}
	if !SecretFilePathAllowed(s.BotTokenFile) {
		return "intake.discord.bot_token_file is outside the allowed secret dirs (" + strings.Join(SecretFileRoots(), ", ") + ")"
	}
	if !strings.HasPrefix(s.StoreFile, "/") {
		return "intake.discord.store_file must be an absolute path"
	}
	return ""
}

// intakeRepoShape accepts "owner/name" or a bare name.
func intakeRepoShape(repo string) bool {
	if repo == "" || strings.ContainsAny(repo, " \t\"'") || strings.Contains(repo, "://") {
		return false
	}
	parts := strings.Split(repo, "/")
	return len(parts) <= 2 && parts[0] != "" && (len(parts) == 1 || parts[1] != "")
}

// errIntakeDiscordTokenUnavailable never carries the token.
var errIntakeDiscordTokenUnavailable = errors.New("intake discord bot token unavailable")

// LoadIntakeDiscordBotToken reads the bot token through the keystore,
// refusing any path outside the allowed secret dirs. The error never
// contains the token.
func LoadIntakeDiscordBotToken(ctx context.Context, path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" || !SecretFilePathAllowed(path) {
		return "", errIntakeDiscordTokenUnavailable
	}
	v, err := keystore.ReadString(ctx, path)
	if err != nil {
		return "", fmt.Errorf("%w: read failed", errIntakeDiscordTokenUnavailable)
	}
	token := strings.TrimSpace(v)
	if token == "" {
		return "", fmt.Errorf("%w: empty", errIntakeDiscordTokenUnavailable)
	}
	return token, nil
}
