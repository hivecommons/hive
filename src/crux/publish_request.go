package crux

// UserSessionPublishIssue is one issue of a session's handed-over publish
// request (crux/agent aliases it).
type UserSessionPublishIssue struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// UserSessionPublishRequest is the whole content of an outbound publish
// request file. It deliberately has no repo, branch or requester field.
type UserSessionPublishRequest struct {
	RFC      UserSessionPublishIssue   `json:"rfc"`
	Children []UserSessionPublishIssue `json:"children"`
}

// Limits of a UserSessionPublishRequest, shared by the session-side check in
// crux/agent and the hive's publish route in pkg/dashboard so the two cannot
// drift. Both sides still enforce them.
const (
	// UserSessionPublishMaxChildren bounds the child issues of one request.
	UserSessionPublishMaxChildren = 20
	// UserSessionPublishMaxTitleRunes bounds a title. GitHub allows 256
	// characters and the hive prefixes a filer tag.
	UserSessionPublishMaxTitleRunes = 200
	// UserSessionPublishMaxBodyBytes bounds one issue body before the hive
	// adds its requested-by note (GitHub allows 65536 characters).
	UserSessionPublishMaxBodyBytes = 48 << 10
)
