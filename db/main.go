package db

import "log"

var InMemoryDB = make(map[string][]string)
var InMemoryManagerIPDB = make(map[string]string)

func InsertIntoDB(repoName string, tag string) {
	InMemoryDB[repoName] = append(InMemoryDB[repoName], tag)

	log.Println("===== InMemoryDB =====")

	for repo, tags := range InMemoryDB {
		log.Printf("Repository: %s", repo)

		for _, t := range tags {
			log.Printf("  Tag: %s", t)
		}
	}

	log.Println("======================")
}

func InsertIntoManagerDB(managerIp string) {
	InMemoryManagerIPDB["manager_ip"] = managerIp
}

func GetFromManagerDB() (string, bool) {
	ip, ok := InMemoryManagerIPDB["manager_ip"]
	return ip, ok
}


func GetFromDB(repoName string) ([]string, bool) {
	tags, ok := InMemoryDB[repoName]
	return tags, ok
}