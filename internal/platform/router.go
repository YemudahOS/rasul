package platform

import (
	"crypto/rand"
	"encoding/json"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type Router struct {
	Config    Config
	snapshot  atomic.Pointer[RoutingSnapshot]
	transport http.RoundTripper
}

func NewRouter(c Config) *Router {
	r := &Router{Config: c, transport: &http.Transport{DialContext: (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext, MaxIdleConns: 100, MaxIdleConnsPerHost: 32, IdleConnTimeout: 30 * time.Second, ResponseHeaderTimeout: 15 * time.Second}}
	empty := RoutingSnapshot{Routes: Routes{}, Targets: Releases{}, Apps: copyApps(c.Apps)}
	r.snapshot.Store(&empty)
	return r
}
func (r *Router) Update(routes Routes) error {
	return r.UpdateSnapshot(RoutingSnapshot{Routes: routes, Targets: Releases{}})
}
func (r *Router) UpdateSnapshot(snapshot RoutingSnapshot) error {
	c := r.Config
	if snapshot.Apps != nil {
		c.Apps = snapshot.Apps
	}
	if e := validateApplications(c); e != nil {
		return e
	}
	if e := Validate(c, snapshot.Routes); e != nil {
		return e
	}
	for name, versions := range snapshot.Targets {
		app, ok := c.App(name)
		if !ok {
			return &fetchError{400}
		}
		for tag, release := range versions {
			if !validRelease(app, tag, release) {
				return &fetchError{400}
			}
		}
	}
	for name, weights := range snapshot.Routes {
		for tag, w := range weights {
			if w > 0 && channel(tag) && snapshot.Targets[name][tag].Service == "" {
				return &fetchError{400}
			}
		}
	}
	copy := RoutingSnapshot{Routes: clone(snapshot.Routes), Targets: cloneReleases(snapshot.Targets), Apps: copyApps(c.Apps)}
	r.snapshot.Store(&copy)
	return nil
}
func (r *Router) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	host := req.Host
	if h, _, e := net.SplitHostPort(host); e == nil {
		host = h
	}
	host = strings.ToLower(host)
	var app App
	found := false
	snapshot := r.snapshot.Load()
	for _, a := range snapshot.Apps {
		if a.Host == host {
			app = a
			found = true
			break
		}
	}
	if !found {
		http.Error(w, "unknown host", 404)
		return
	}
	weights := snapshot.Routes[app.Name]
	n, e := rand.Int(rand.Reader, big.NewInt(100))
	if e != nil {
		http.Error(w, "routing unavailable", 503)
		return
	}
	bucket := int(n.Int64())
	tag := ""
	for t, weight := range weights {
		if bucket < weight {
			tag = t
			break
		}
		bucket -= weight
	}
	if tag == "" {
		http.Error(w, "no active route", 503)
		return
	}
	service := snapshot.Targets[app.Name][tag].Service
	if service == "" {
		service = ServiceName(app, tag)
	}
	target := &url.URL{Scheme: "http", Host: net.JoinHostPort(service, strconv.Itoa(app.Port))}
	proxy := httputil.ReverseProxy{Transport: r.transport, Rewrite: func(p *httputil.ProxyRequest) { p.SetURL(target); p.Out.Host = p.In.Host; p.SetXForwarded() }, ErrorHandler: func(w http.ResponseWriter, r *http.Request, e error) { http.Error(w, "upstream unavailable", 502) }}
	proxy.ServeHTTP(w, req)
}
func FetchRoutes(client *http.Client, endpoint, token string, r *Router) error {
	u, e := url.Parse(endpoint)
	if e != nil {
		return e
	}
	query := u.Query()
	query.Set("format", "snapshot")
	u.RawQuery = query.Encode()
	endpoint = u.String()
	req, e := http.NewRequest("GET", endpoint, nil)
	if e != nil {
		return e
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, e := client.Do(req)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return &fetchError{res.StatusCode}
	}
	var raw json.RawMessage
	if e = json.NewDecoder(http.MaxBytesReader(nil, res.Body, 1<<20)).Decode(&raw); e != nil {
		return e
	}
	var shape map[string]json.RawMessage
	if e = json.Unmarshal(raw, &shape); e != nil {
		return e
	}
	if _, ok := shape["routes"]; ok {
		var snapshot RoutingSnapshot
		if e = json.Unmarshal(raw, &snapshot); e != nil {
			return e
		}
		return r.UpdateSnapshot(snapshot)
	}
	var routes Routes
	if e = json.Unmarshal(raw, &routes); e != nil {
		return e
	}
	return r.Update(routes)
}

type fetchError struct{ status int }

func (e *fetchError) Error() string { return "route fetch status " + strconv.Itoa(e.status) }
