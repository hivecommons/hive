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
