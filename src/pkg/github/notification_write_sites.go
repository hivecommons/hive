package github

// NotificationWriteSite is the classification of one producer of
// notification-capable GitHub writes.
type NotificationWriteSite struct {
	Class NotificationClass
	// Passthrough marks a wrapper that forwards its caller's write; the
	// shadow attribution looks past it to the caller and falls back to it
	// only when the caller is not inventoried.
	Passthrough bool
}

// notificationWriteSites is the inventory of every function under src/pkg
// and src/cmd that calls a notification-capable write primitive
// (CreateIssueComment, CreateIssueCommentBudgeted, PostNoteOrFold,
// PostClaimNote, PullRequests.CreateReview, RequestReviewers) or records a
// suppressed note. Keys are "<package>.<function>" or
// "<package>.(*Recv).<method>", the form runtime reports with closures
// stripped. TestNotificationWriteSitesInventory fails when a new call site
// is added without an entry here, so every write carries a class tag. The
// same table is documented in src/docs/notifications.md.
var notificationWriteSites = map[string]NotificationWriteSite{
	// Passthrough wrappers.
	"github.(*Client).CreateIssueCommentBudgeted":          {Class: NotificationClassStatus, Passthrough: true},
	"github.(*Client).PostNoteOrFold":                      {Class: NotificationClassStatus, Passthrough: true},
	"github.(*Client).RequestReviewers":                    {Class: NotificationClassRequiredReview, Passthrough: true},
	"main.(*repoForgeRouter).CreateIssueComment":           {Class: NotificationClassAttention, Passthrough: true},
	"main.liveTriageCommenter.CreateIssueComment":          {Class: NotificationClassAttention, Passthrough: true},
	"github.(*Client).UpsertIssueMarkerComment":            {Class: NotificationClassStatus, Passthrough: true},
	"github.(*Client).editIssueMarkerComment":              {Class: NotificationClassStatus, Passthrough: true},
	"github.(*clientStatusForge).CreateComment":            {Class: NotificationClassStatus, Passthrough: true},
	"mergelane.(*RESTGitHub).CreateIssueComment":           {Class: NotificationClassStatus, Passthrough: true},
	"worksource.(*forgeWorkSource).AddComment":             {Class: NotificationClassAttention, Passthrough: true},
	"worksource.(*githubIssuesSource).AddComment":          {Class: NotificationClassAttention, Passthrough: true},
	"github.(*Client).PostIssueNote":                       {Class: NotificationClassStatus, Passthrough: true},
	"github.(*Client).PostInformationalIssueNote":          {Class: NotificationClassStatus, Passthrough: true},
	"github.(*Client).foldReviewFollowUps":                 {Class: NotificationClassStatus},
	"automerge.(*engineStatusForge).CreateComment":         {Class: NotificationClassStatus, Passthrough: true},
	"main.(*reviewForgeRouter).CreateIssueCommentBudgeted": {Class: NotificationClassStatus, Passthrough: true},

	// status: bookkeeping readable on demand.
	"automerge.(*Engine).trainPRVoid":                         {Class: NotificationClassStatus},
	"main.(*gapIssueFiler).CommentGap":                        {Class: NotificationClassStatus},
	"main.improveGitHubFiler.Annotate":                        {Class: NotificationClassStatus},
	"main.reviewFeedbackSweep.acknowledgeRules":               {Class: NotificationClassStatus},
	"main.reviewFeedbackSweep.answerCommandRequests":          {Class: NotificationClassStatus},
	"dashboard.(*ContributeWSHub).markAlreadyDoneIssue":       {Class: NotificationClassStatus},
	"dashboard.ghVerifiedCloseForge.CloseVerified":            {Class: NotificationClassStatus},
	"dashboard.(*ContributeWSHub).releaseGateParkLabel":       {Class: NotificationClassStatus},
	"dashboard.(*ContributeWSHub).releaseToolingBlockedLabel": {Class: NotificationClassStatus},
	"dashboard.(*Server).armRebaseThenMerge":                  {Class: NotificationClassStatus},
	"dashboard.(*Server).deliverAdjudicationVerdict":          {Class: NotificationClassStatus},
	"dashboard.(*Server).executeDelegatedDecisionAs":          {Class: NotificationClassStatus},
	"dashboard.(*Server).handlePullRequestMergeDecision":      {Class: NotificationClassStatus},
	"dashboard.(*Server).handleRepoItemAdoptNow":              {Class: NotificationClassStatus},
	"dashboard.(*Server).handleRepoItemBlockerClosePartial":   {Class: NotificationClassStatus},
	"dashboard.(*Server).handleRepoItemDecision":              {Class: NotificationClassStatus},
	"dashboard.(*Server).handleRepoItemGiveBackToAgents":      {Class: NotificationClassStatus},
	"dashboard.(*Server).handleRepoItemOwnerWillDo":           {Class: NotificationClassStatus},
	"dashboard.(*Server).handleRepoItemReleaseQueue":          {Class: NotificationClassStatus},
	"dashboard.(*Server).handleRepoItemSentinelConfirm":       {Class: NotificationClassStatus},
	"dashboard.(*Server).handleRepoItemSHAWaiver":             {Class: NotificationClassStatus},
	"dashboard.(*Server).handleReviewQueueSupersededClose":    {Class: NotificationClassStatus},
	"dashboard.(*Server).mirrorPlanWith":                      {Class: NotificationClassStatus},
	"dashboard.noteHiveNewsRFCReuse":                          {Class: NotificationClassStatus},
	"github.(*Client).CloseIssueForConfiguredLinePR":          {Class: NotificationClassStatus},
	"github.(*Client).ReleaseFiledForHelpByOperator":          {Class: NotificationClassStatus},
	"github.(*Client).WithdrawPersonClaimNoting":              {Class: NotificationClassStatus},
	"github.codeScanningForge.CloseIssue":                     {Class: NotificationClassStatus},
	"github.(*Client).ApproveIssueRelease":                    {Class: NotificationClassStatus},
	"github.(*Client).ApplyWorkflowFollowUp":                  {Class: NotificationClassStatus},
	"github.(*Client).DropAlreadyDoneForFailingCheck":         {Class: NotificationClassStatus},
	"github.(*Client).PostFleetReportCleared":                 {Class: NotificationClassStatus},
	"github.(*Client).PostFleetReportRecovery":                {Class: NotificationClassStatus},
	"github.(*Client).PostFleetReportRollup":                  {Class: NotificationClassStatus},
	"github.(*Client).NoteDependencyBotRedIssue":              {Class: NotificationClassStatus},
	"github.(*Client).SweepLegacyFleetReportIssues":           {Class: NotificationClassStatus},
	"github.(*Client).closeDecomposedParent":                  {Class: NotificationClassStatus},
	"github.(*Client).closeIssueForMergedPRClaimWithIssue":    {Class: NotificationClassStatus},
	"forgesweep.(*Sweeper).closeOne":                          {Class: NotificationClassStatus},
	"github.(*Client).closeDoneTracker":                       {Class: NotificationClassStatus},
	"github.(*Client).closeVerified":                          {Class: NotificationClassStatus},
	"github.(*Client).parkVerifiedForClose":                   {Class: NotificationClassStatus},
	"github.(*Client).closeSupersededPRDecision":              {Class: NotificationClassStatus},
	"github.(*Client).fileReviewBacklog":                      {Class: NotificationClassStatus},
	"github.(*Client).foldSentinelNotice":                     {Class: NotificationClassStatus},
	"github.(*Client).holdBlockedWait":                        {Class: NotificationClassStatus},
	"github.(*Client).HoldIssueOnWait":                        {Class: NotificationClassStatus},
	"github.(*Client).upsertFleetReportSeenLog":               {Class: NotificationClassStatus},
	"github.(*Client).markInProgressStarted":                  {Class: NotificationClassStatus},
	"github.(*Client).postUnblockedNote":                      {Class: NotificationClassStatus},
	"github.(*Client).releaseFiledForHelp":                    {Class: NotificationClassStatus},
	"github.(*Client).retractFiledForHelpReleaseNote":         {Class: NotificationClassStatus},
	"github.(*Client).PostTransientRetestComment":             {Class: NotificationClassStatus},
	"github.(*Client).priorArtGateClose":                      {Class: NotificationClassStatus},
	"github.(*Client).reconcileBlockedTargets":                {Class: NotificationClassStatus},
	"github.(*Client).recheckHeldArtifacts":                   {Class: NotificationClassStatus},
	"github.(*Client).recheckHeldWaits":                       {Class: NotificationClassStatus},
	"github.(*Client).recordReviewEvidenceMerge":              {Class: NotificationClassStatus},
	"github.SyncIssueStageLabelsWith":                         {Class: NotificationClassStatus},
	"github.ensureIssueStagePRLink":                           {Class: NotificationClassStatus},
	"github.githubIssueBacklogSink.AppendToItem":              {Class: NotificationClassStatus},
	"github.githubIssueBacklogSink.CloseItem":                 {Class: NotificationClassStatus},
	"github.githubIssueBacklogSink.LiftBlock":                 {Class: NotificationClassStatus},
	"github.handleMergedPRIssueStage":                         {Class: NotificationClassStatus},
	"github.runRecheckSoak":                                   {Class: NotificationClassStatus},
	"main.postReviewAcknowledgements":                         {Class: NotificationClassStatus},
	"main.recordReviewDeltaRestamps":                          {Class: NotificationClassStatus},
	"main.releaseGreenHold":                                   {Class: NotificationClassStatus},
	"main.rfcNotifySource.Comment":                            {Class: NotificationClassStatus},
	"main.unparkEscalatedPR":                                  {Class: NotificationClassStatus},
	"mention.(*StageCommenter).Post":                          {Class: NotificationClassStatus},

	// attention: asks a person to look or act.
	"automerge.(*Engine).trainPRSendBack":                      {Class: NotificationClassAttention},
	"dashboard.(*ContributeWSHub).deliverFixRepoWithheldNotes": {Class: NotificationClassAttention},
	"dashboard.(*ContributeWSHub).needsDecisionParkPost":       {Class: NotificationClassAttention},
	"dashboard.(*ContributeWSHub).noteAlreadyDoneUnverified":   {Class: NotificationClassAttention},
	"dashboard.(*ContributeWSHub).noteForkArchivedRefusal":     {Class: NotificationClassAttention},
	"dashboard.(*ContributeWSHub).parkWrongBase":               {Class: NotificationClassAttention},
	"dashboard.(*Server).applyStallFallback":                   {Class: NotificationClassAttention},
	"dashboard.(*Server).handleReviewPipelineSendToHuman":      {Class: NotificationClassAttention},
	"dashboard.(*Server).reportDelegatedNotLanded":             {Class: NotificationClassAttention},
	"dashboard.(*Server).reroutePickupLapsed":                  {Class: NotificationClassAttention},
	"dashboard.(*Server).rerouteRepoItem":                      {Class: NotificationClassAttention},
	"dashboard.(*Server).settleRebaseMergeLedger":              {Class: NotificationClassAttention},
	"github.(*Client).NudgeTrackingIssueClosingRefs":           {Class: NotificationClassAttention},
	"github.(*Client).PostIssueAttention":                      {Class: NotificationClassAttention},
	"github.(*Client).appendFoldedFinding":                     {Class: NotificationClassAttention},
	"github.(*Client).commentOnHumanFiledTwin":                 {Class: NotificationClassAttention},
	"github.(*Client).planOrCreateIssue":                       {Class: NotificationClassAttention},
	"github.(*Client).handleOneIssueRequestFrom":               {Class: NotificationClassAttention},
	"github.(*Client).noteDuplicateGuardOnIssues":              {Class: NotificationClassAttention},
	"github.(*Client).parkClankerPR":                           {Class: NotificationClassAttention},
	"github.(*Client).closeClankerPR":                          {Class: NotificationClassAttention},
	"github.(*Client).parkUnansweredNoPRIssue":                 {Class: NotificationClassAttention},
	"github.(*Client).redirectToExistingPR":                    {Class: NotificationClassAttention},
	"github.(*Client).relayNotAgentWorkNote":                   {Class: NotificationClassAttention},
	"github.(*Client).relayScannerNote":                        {Class: NotificationClassAttention},
	"github.(*Client).remindAttention":                         {Class: NotificationClassAttention},
	"github.(*Client).resolveDuplicateFixPair":                 {Class: NotificationClassAttention},
	"github.(*Client).parkFixerSupersededClaim":                {Class: NotificationClassAttention},
	"github.(*Client).upsertScannerNote":                       {Class: NotificationClassAttention},
	"github.(*Client).warnProwLgtmUnbound":                     {Class: NotificationClassAttention},
	"github.attentionDelivery.Post":                            {Class: NotificationClassAttention},
	"main.(*forgeRequestRelay).askReporterOnce":                {Class: NotificationClassAttention},
	"main.(*forgeRequestRelay).handleIssue":                    {Class: NotificationClassAttention},
	"main.claimEscalationLookup":                               {Class: NotificationClassAttention},
	"main.kickNoProgressParker":                                {Class: NotificationClassAttention},
	"main.factCheckSweep.needsHuman":                           {Class: NotificationClassAttention},
	"main.noteHeldPRUpdateStopped":                             {Class: NotificationClassAttention},
	"main.reviewFeedbackSweep.checkRuleReply":                  {Class: NotificationClassAttention},
	"main.reviewFeedbackSweep.postNeedsHuman":                  {Class: NotificationClassAttention},
	"main.reviewFeedbackSweep.proposeRuleHome":                 {Class: NotificationClassAttention},
	"main.rfcCoverageForge.CreateComment":                      {Class: NotificationClassAttention},
	"main.runEscalationSweep":                                  {Class: NotificationClassAttention},
	"main.sweepDependencyBotHandoffs":                          {Class: NotificationClassAttention},
	"main.workflowHandoffParker":                               {Class: NotificationClassAttention},
	"mention.(*Responder).HandleAgentEvent":                    {Class: NotificationClassAttention},
	"mergelane.(*round).ensureForkWaitComment":                 {Class: NotificationClassAttention},
	"prfollowup.postStaleHeadPushNotes":                        {Class: NotificationClassAttention},
	"scheduler.(*Scheduler).judgePriorArt":                     {Class: NotificationClassAttention},
	"scheduler.(*Scheduler).parkUnclearIssue":                  {Class: NotificationClassAttention},
	"scheduler.(*Scheduler).postTriageClarifyComment":          {Class: NotificationClassAttention},

	// required_review: a review submission or request a merge depends on.
	"github.(*Client).QueuePRAutoMergeWithNoteResultAtHead": {Class: NotificationClassRequiredReview},
	"github.(*Client).handleOneReviewRequest":               {Class: NotificationClassRequiredReview},
	"github.(*Client).postCommentOnlyReview":                {Class: NotificationClassRequiredReview},
	"github.(*Client).rerequestReview":                      {Class: NotificationClassRequiredReview},
	"main.reviewFeedbackSweep.rerequestAddressedReviews":    {Class: NotificationClassRequiredReview},
	"main.reviewFeedbackSweep.rerequestStaleApprovals":      {Class: NotificationClassRequiredReview},

	// protocol_command: machine-consumed comments.
	"dashboard.(*Server).parkLaneIssueOnBlocker":         {Class: NotificationClassProtocolCommand},
	"dashboard.postClaimComment":                         {Class: NotificationClassProtocolCommand},
	"github.(*Client).PostClaimNote":                     {Class: NotificationClassProtocolCommand},
	"github.(*Client).reportOperatorPullRequestApproval": {Class: NotificationClassProtocolCommand},
	"main.githubClaimHooksOn":                            {Class: NotificationClassProtocolCommand},
	"github.(*Client).postBlockedOnMarkerComment":        {Class: NotificationClassProtocolCommand},
	"github.(*Client).markBlockedPRSuccessor":            {Class: NotificationClassProtocolCommand},
	"github.blockedSuccessorRetargetIssue":               {Class: NotificationClassProtocolCommand},
	"github.retargetBlockedOnAll":                        {Class: NotificationClassProtocolCommand},

	// security_event: trust and integrity signals.
	"github.(*Client).handleOnePRRequest":           {Class: NotificationClassSecurityEvent},
	"github.(*Client).markReporterTrustAwaiting":    {Class: NotificationClassSecurityEvent},
	"github.(*Client).reconcileReporterTrustSignal": {Class: NotificationClassSecurityEvent},
	"main.enforceHoldGuard":                         {Class: NotificationClassSecurityEvent},
}

// NotificationWriteSites returns a copy of the write-site inventory.
func NotificationWriteSites() map[string]NotificationWriteSite {
	out := make(map[string]NotificationWriteSite, len(notificationWriteSites))
	for k, v := range notificationWriteSites {
		out[k] = v
	}
	return out
}
