package db


var InMemoryDB = make(map[string][]string)

func InsertIntoDB(repoName string, tag string) {
	InMemoryDB[repoName] = append(InMemoryDB[repoName], tag)
}

func GetFromDB(repoName string) ([]string, bool) {
	tags, ok := InMemoryDB[repoName]
	return tags, ok
}