package mojaloop

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type publicOrigin struct {
	host string
	url  string
}

func parsePublicOrigin(raw string) (publicOrigin, error) {
	if raw == "" {
		return publicOrigin{}, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.ForceQuery || u.RawQuery != "" ||
		strings.ContainsAny(raw, "%#") || loopbackHost(u.Host) {
		return publicOrigin{}, errors.New("-public-url must be a dedicated HTTPS origin, such as https://rasul.example.com")
	}
	if port := u.Port(); port != "" {
		value, err := strconv.ParseUint(port, 10, 16)
		if err != nil || value == 0 || strconv.FormatUint(value, 10) != port {
			return publicOrigin{}, errors.New("-public-url has an invalid port")
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return publicOrigin{}, errors.New("-public-url has an invalid port")
	}
	host := httpsAuthority(u.Host)
	return publicOrigin{host: host, url: "https://" + host}, nil
}

func httpsAuthority(host string) string {
	return strings.TrimSuffix(strings.ToLower(host), ":443")
}

func loopbackHost(host string) bool {
	if value, _, err := net.SplitHostPort(host); err == nil {
		host = value
	}
	return strings.EqualFold(host, "localhost") || net.ParseIP(strings.Trim(host, "[]")).IsLoopback()
}

func (d *dashboard) requestOrigin(r *http.Request) string {
	protocol := r.Header.Values("X-Forwarded-Proto")
	if d.publicOrigin.host != "" && httpsAuthority(r.Host) == d.publicOrigin.host {
		peer, _, err := net.SplitHostPort(r.RemoteAddr)
		if err == nil && net.ParseIP(peer).IsLoopback() && len(protocol) == 1 && protocol[0] == "https" {
			return d.publicOrigin.url
		}
		return ""
	}
	if len(protocol) == 0 && loopbackHost(r.Host) {
		return "http://" + r.Host
	}
	return ""
}
