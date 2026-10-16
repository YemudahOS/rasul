package monitoring

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"strings"
)

func (d *dockerClient) logs(ctx context.Context, id string) (string, error) {
	var inspect struct{ Config struct{ Tty bool } }
	if err := d.get(ctx, "/containers/"+id+"/json", &inspect); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", d.base+"/containers/"+id+"/logs?stdout=true&stderr=true&timestamps=true&tail=100", nil)
	if err != nil {
		return "", err
	}
	res, err := d.client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", fmt.Errorf("container logs unavailable with this logging driver")
	}
	if inspect.Config.Tty {
		b, err := io.ReadAll(io.LimitReader(res.Body, 32768))
		return string(b), err
	}
	return readLogFrames(io.LimitReader(res.Body, 65536))
}
func readLogFrames(r io.Reader) (string, error) {
	var out strings.Builder
	for out.Len() < 32768 {
		var header [8]byte
		_, err := io.ReadFull(r, header[:])
		if err == io.EOF {
			return out.String(), nil
		}
		if err != nil {
			return out.String(), err
		}
		length := int64(binary.BigEndian.Uint32(header[4:]))
		if length > 1<<20 {
			return out.String(), fmt.Errorf("log frame too large")
		}
		remaining := int64(32768 - out.Len())
		if length > remaining {
			length = remaining
		}
		if _, err = io.CopyN(&out, r, length); err != nil {
			return out.String(), err
		}
	}
	return out.String(), nil
}
