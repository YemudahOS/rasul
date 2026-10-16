package monitoring

import "time"

const Interval = 15 * time.Second
const StaleAfter = 60 * time.Second

type filesystemStats struct{ Total, Available, Used, Inodes, InodesFree uint64 }

type Filesystem struct {
	Mount      string `json:"mount"`
	Total      uint64 `json:"total"`
	Available  uint64 `json:"available"`
	Used       uint64 `json:"used"`
	Inodes     uint64 `json:"inodes"`
	InodesFree uint64 `json:"inodes_free"`
}
type Network struct {
	Name   string  `json:"name"`
	RX     uint64  `json:"rx"`
	TX     uint64  `json:"tx"`
	RXRate float64 `json:"rx_rate"`
	TXRate float64 `json:"tx_rate"`
}
type DiskIO struct {
	Name      string  `json:"name"`
	ReadRate  float64 `json:"read_rate"`
	WriteRate float64 `json:"write_rate"`
}
type Host struct {
	CPU         *float64     `json:"cpu"`
	CPUs        int          `json:"cpus"`
	MemoryTotal uint64       `json:"memory_total"`
	MemoryUsed  uint64       `json:"memory_used"`
	SwapTotal   uint64       `json:"swap_total"`
	SwapUsed    uint64       `json:"swap_used"`
	Uptime      float64      `json:"uptime"`
	Load        []float64    `json:"load"`
	Filesystems []Filesystem `json:"filesystems"`
	Networks    []Network    `json:"networks"`
	Disks       []DiskIO     `json:"disks"`
}
type Probe struct {
	State   string  `json:"state"`
	Status  int     `json:"status,omitempty"`
	Latency float64 `json:"latency_ms,omitempty"`
	Error   string  `json:"error,omitempty"`
}
type Container struct {
	Ports       []PublishedPort `json:"ports,omitempty"`
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Image       string          `json:"image"`
	Service     string          `json:"service"`
	App         string          `json:"app,omitempty"`
	Tag         string          `json:"tag,omitempty"`
	State       string          `json:"state"`
	Health      string          `json:"health"`
	Restarts    int             `json:"restarts"`
	ExitCode    int             `json:"exit_code"`
	Error       string          `json:"error,omitempty"`
	CPU         *float64        `json:"cpu"`
	Memory      uint64          `json:"memory"`
	MemoryLimit uint64          `json:"memory_limit"`
	RX          uint64          `json:"rx"`
	TX          uint64          `json:"tx"`
	ReadBytes   uint64          `json:"read_bytes"`
	WriteBytes  uint64          `json:"write_bytes"`
	Probe       Probe           `json:"probe"`
}
type Report struct {
	Security   *SecuritySample `json:"security,omitempty"`
	NodeID     string          `json:"node_id"`
	Time       time.Time       `json:"time"`
	Host       Host            `json:"host"`
	Containers []Container     `json:"containers"`
	Errors     []string        `json:"errors"`
	Logs       []LogResult     `json:"logs,omitempty"`
}
type ServiceProbe struct {
	Service string `json:"service"`
	App     string `json:"app"`
	Tag     string `json:"tag"`
	Port    int    `json:"port"`
	Path    string `json:"path"`
}
type AgentConfig struct {
	Endpoint string `json:"endpoint"`
	Token    string `json:"token"`
	NodeID   string `json:"node_id"`
}
type LogRequest struct {
	ID        string `json:"id"`
	Container string `json:"container"`
}
type LogResult struct {
	ID    string `json:"id"`
	Text  string `json:"text"`
	Error string `json:"error,omitempty"`
}
type Reply struct {
	Services []ServiceProbe `json:"services"`
	Logs     []LogRequest   `json:"logs,omitempty"`
}
