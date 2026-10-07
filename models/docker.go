package models

type PushDataType struct {
	PushedAt int64  `json:"pushed_at"`
	Pusher   string `json:"pusher"`
	Tag      string `json:"tag"`
}


type DockerRepositoryType struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	RepoName  string `json:"repo_name"`
	RepoURL   string `json:"repo_url"`
	Status    string `json:"status"`
}

type DockerWebhook struct {
	PushData PushDataType `json:"push_data"`
	Repository DockerRepositoryType `json:"repository"`
}