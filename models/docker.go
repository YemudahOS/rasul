package models



type DockerWebhook struct {
	PushData struct {
		PushedAt int64  `json:"pushed_at"`
		Pusher   string `json:"pusher"`
		Tag      string `json:"tag"`
	} `json:"push_data"`

	Repository struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
		RepoName  string `json:"repo_name"`
		RepoURL   string `json:"repo_url"`
		Status    string `json:"status"`
	} `json:"repository"`
}