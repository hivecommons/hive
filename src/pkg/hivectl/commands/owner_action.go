package commands

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/spoke"
	"github.com/spf13/cobra"
)

// Owner approvals for self-hosted hive actions (#24408, #24789). The hive runs
// an action delivered in its heartbeat reply only with a signature from the
// owner's own key; these commands make and use that key locally, so it never
// reaches the hub.

var ownerActionKinds = []string{"upgrade", "switch_channel", "restart", "breaker", "reset_agent_restarts"}

const ownerActionMaxTTL = 15 * time.Minute

type ownerActionRequest struct {
	ID       string                     `json:"id"`
	Kind     string                     `json:"kind"`
	Args     map[string]string          `json:"args,omitempty"`
	Approval *spoke.OwnerActionApproval `json:"approval"`
}

func newOwnerActionCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "owner-action",
		Short: "Create an owner key and sign actions for a self-hosted hive",
		Long: "A self-hosted hive runs an upgrade, restart, pause or agent restart reset queued on the hub only\n" +
			"with an approval signed by its owner's own key, enrolled on the hive as hub.owner_action_public_key.\n" +
			"These commands run locally and never contact the hub or the hive.",
		Example: `  hivectl owner-action keygen --key-file ~/.config/hive/owner-action.key
  hivectl owner-action sign --key-file ~/.config/hive/owner-action.key --hive byo-alice--demo --owner alice --kind restart`,
		Args: argsNone(),
	}
	cmd.AddCommand(newOwnerActionKeygenCommand(), newOwnerActionSignCommand())
	return cmd
}

func newOwnerActionKeygenCommand() *cobra.Command {
	var keyFile string
	cmd := &cobra.Command{
		Use:     "keygen",
		Short:   "Create an Ed25519 owner key and print the public key to enroll on the hive",
		Example: "  hivectl owner-action keygen --key-file ~/.config/hive/owner-action.key",
		Args:    argsNone(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if keyFile == "" {
				return &usageError{message: "--key-file is required"}
			}
			pub, priv, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				return err
			}
			f, err := os.OpenFile(keyFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return fmt.Errorf("writing owner key: %w", err)
			}
			if _, err := f.WriteString(hex.EncodeToString(priv.Seed()) + "\n"); err != nil {
				_ = f.Close()
				return fmt.Errorf("writing owner key: %w", err)
			}
			if err := f.Close(); err != nil {
				return fmt.Errorf("writing owner key: %w", err)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Private key written to %s. Keep it off the hub and off the hive.\n"+
				"Enroll the public key in the hive's hive.yaml:\n\nhub:\n  owner_action_public_key: %q\n  owner_actions: [upgrade, restart, breaker, reset_agent_restarts]\n",
				keyFile, hex.EncodeToString(pub))
			return err
		},
	}
	cmd.Flags().StringVar(&keyFile, "key-file", "", "path for the new private key (must not exist)")
	return cmd
}

func newOwnerActionSignCommand() *cobra.Command {
	var keyFile, hiveID, owner, kind, id string
	var rawArgs []string
	var ttl time.Duration
	cmd := &cobra.Command{
		Use:   "sign",
		Short: "Sign one owner action and print the request to paste into My Hives",
		Example: `  hivectl owner-action sign --key-file owner.key --hive byo-alice--demo --owner alice --kind upgrade --arg channel=stable
  hivectl owner-action sign --key-file owner.key --hive byo-alice--demo --owner alice --kind breaker --arg state=engage`,
		Args: argsNone(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			req, err := signOwnerAction(keyFile, hiveID, owner, kind, id, rawArgs, ttl, time.Now())
			if err != nil {
				return err
			}
			out, err := json.Marshal(req)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), string(out))
			return err
		},
	}
	cmd.Flags().StringVar(&keyFile, "key-file", "", "owner private key made by keygen")
	cmd.Flags().StringVar(&hiveID, "hive", "", "self-hosted hive ID (byo-...)")
	cmd.Flags().StringVar(&owner, "owner", "", "your GitHub login, as registered on the hub")
	cmd.Flags().StringVar(&kind, "kind", "", "action: "+strings.Join(ownerActionKinds, ", "))
	cmd.Flags().StringArrayVar(&rawArgs, "arg", nil, "action argument as key=value (repeatable)")
	cmd.Flags().StringVar(&id, "id", "", "action ID (default: random)")
	cmd.Flags().DurationVar(&ttl, "ttl", 10*time.Minute, "approval lifetime, at most 15m")
	return cmd
}

func signOwnerAction(keyFile, hiveID, owner, kind, id string, rawArgs []string, ttl time.Duration, now time.Time) (*ownerActionRequest, error) {
	switch {
	case keyFile == "" || hiveID == "" || owner == "" || kind == "":
		return nil, &usageError{message: "--key-file, --hive, --owner and --kind are required"}
	case !strings.HasPrefix(hiveID, "byo-"):
		return nil, &usageError{message: "--hive must be a self-hosted hive ID (byo-...)"}
	case !slices.Contains(ownerActionKinds, kind):
		return nil, &usageError{message: "--kind must be one of " + strings.Join(ownerActionKinds, ", ")}
	case ttl <= 0 || ttl > ownerActionMaxTTL:
		return nil, &usageError{message: "--ttl must be greater than 0 and at most 15m"}
	}
	args := map[string]string{}
	for _, kv := range rawArgs {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, &usageError{message: fmt.Sprintf("--arg %q must be key=value", kv)}
		}
		args[k] = v
	}
	if len(args) == 0 {
		args = nil
	}
	if id == "" {
		var b [12]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, err
		}
		id = "oa-" + hex.EncodeToString(b[:])
	}
	if len(id) > 128 {
		return nil, &usageError{message: "--id must be at most 128 characters"}
	}
	raw, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, fmt.Errorf("reading owner key: %w", err)
	}
	seed := strings.TrimSpace(string(raw))
	if b, err := hex.DecodeString(seed); err != nil || len(b) != ed25519.SeedSize {
		return nil, errors.New("owner key file must hold a 64-character hex Ed25519 seed (made by keygen)")
	}
	expires := now.Add(ttl).Unix()
	payload := spoke.OwnerActionSigningPayload(hiveID, id, kind, args, owner, expires)
	return &ownerActionRequest{
		ID: id, Kind: kind, Args: args,
		Approval: &spoke.OwnerActionApproval{ExpiresAt: expires, Signature: spoke.SignBody(seed, payload)},
	}, nil
}
