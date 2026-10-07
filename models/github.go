package models



type PusherType struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

type RepositoryType struct {
	Name     string `json:"name"`
	FullName string `json:"full_name"`
}

type HeadCommitType struct {
	ID      string `json:"id"`
	Message string `json:"message"`
	URL     string `json:"url"`
}

type PushEvent struct {
	Ref          string           `json:"ref"`
	Before       string           `json:"before"`
	After        string           `json:"after"`

	Repository   RepositoryType   `json:"repository"`
	Pusher       PusherType       `json:"pusher"`
	HeadCommit   HeadCommitType   `json:"head_commit"`
}