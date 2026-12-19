package dashboard

import "time"

// The background rework sweep started by NewContributeWSHub reads the hub
// config and sweeps the claims ledger on the wall clock. Tests mutate that
// config after the hub is built and drive sweepReworkOffers with explicit
// times, so a live loop races with them (-race) and can release a claim under
// a test that has not asked for it. Park it; nothing here exercises the loop.
func init() { reworkOfferTickInterval = 24 * time.Hour }
