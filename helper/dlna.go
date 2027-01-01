package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	defaultPlayerPort = 9197
	avTransport       = "urn:schemas-upnp-org:service:AVTransport:1"
)

// dlna controls the built-in player of the TV.
type dlna struct {
	descriptionURL string
	description    string // filled in by connect
	controlURL     string
	http           *http.Client
}

func newDLNA(descriptionURL string) *dlna {
	return &dlna{
		descriptionURL: descriptionURL,
		http: &http.Client{
			// No proxy: the TV is in the home network.
			Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true},
			// The TV does not ask to go to other addresses, and another device is not allowed to.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

var (
	serviceRe    = regexp.MustCompile(`(?s)<service>.*?</service>`)
	controlURLRe = regexp.MustCompile(`<controlURL>(.*?)</controlURL>`)
	stateRe      = regexp.MustCompile(`<CurrentTransportState>(.*?)<`)
	relTimeRe    = regexp.MustCompile(`<RelTime>(.*?)<`)
	currentURIRe = regexp.MustCompile(`<CurrentURI>(.*?)<`)
	errorCodeRe  = regexp.MustCompile(`<errorCode>(.*?)<`)
)

// playerError: the TV answered with a refusal.
type playerError struct {
	status int
	code   string // UPnP code, may be empty
}

func (e *playerError) Error() string {
	return fmt.Sprintf("the TV answered HTTP %d, code %q", e.status, e.code)
}

func (e *playerError) why() reason {
	return reason{Code: "playerRefused", Args: []string{strconv.Itoa(e.status), e.code}}
}

var errNoAVTransport = because("noAVTransport", "the TV has no AVTransport")

// isBusy: code 701, the command is not possible in this state. The player answers Play this way
// if it has already started playing by itself.
func isBusy(err error) bool {
	var e *playerError
	return errors.As(err, &e) && e.code == "701"
}

func (d *dlna) describe(ctx context.Context, timeout time.Duration) (string, error) {
	return d.do(ctx, timeout, http.MethodGet, d.descriptionURL, "", nil)
}

// connect finds out the control address of the player.
func (d *dlna) connect(ctx context.Context) error {
	return retry(ctx, 3, func() error {
		body, err := d.describe(ctx, 5*time.Second)
		if err != nil {
			return err
		}
		for _, service := range serviceRe.FindAllString(body, -1) {
			m := controlURLRe.FindStringSubmatch(service)
			if m == nil || !strings.Contains(service, ":AVTransport:") {
				continue
			}
			base, _ := url.Parse(d.descriptionURL)
			control, err := base.Parse(html.UnescapeString(m[1]))
			if err != nil {
				return err
			}
			if control.Scheme != "http" || control.Hostname() != base.Hostname() {
				return because("playerForeign", "the player gave someone else's control address")
			}
			d.controlURL, d.description = control.String(), body
			return nil
		}
		return errNoAVTransport
	})
}

func (d *dlna) setURI(ctx context.Context, streamURL string) error {
	didl := `<DIDL-Lite xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/">` +
		`<item id="1" parentID="0" restricted="1"><dc:title>Chrome</dc:title><upnp:class>object.item.videoItem</upnp:class>` +
		`<res protocolInfo="http-get:*:video/mpeg:` + dlnaFeatures + `">` + streamURL + `</res></item></DIDL-Lite>`
	args := "<CurrentURI>" + streamURL + "</CurrentURI><CurrentURIMetaData>" + html.EscapeString(didl) + "</CurrentURIMetaData>"
	return retry(ctx, 3, func() error {
		_, err := d.action(ctx, 12*time.Second, "SetAVTransportURI", args)
		return err
	})
}

func (d *dlna) play(ctx context.Context) error {
	_, err := d.action(ctx, 12*time.Second, "Play", "<Speed>1</Speed>")
	return err
}

func (d *dlna) pause(ctx context.Context) error {
	_, err := d.action(ctx, 3*time.Second, "Pause", "")
	return err
}

func (d *dlna) stop(ctx context.Context, timeout time.Duration) error {
	_, err := d.action(ctx, timeout, "Stop", "")
	return err
}

// state returns the state of the player: PLAYING, STOPPED, TRANSITIONING and others.
func (d *dlna) state(ctx context.Context) (string, error) {
	return d.query(ctx, "GetTransportInfo", stateRe)
}

func (d *dlna) position(ctx context.Context) (string, error) {
	return d.query(ctx, "GetPositionInfo", relTimeRe)
}

// currentURI: what the player has open now.
func (d *dlna) currentURI(ctx context.Context) (string, error) {
	uri, err := d.query(ctx, "GetMediaInfo", currentURIRe)
	return html.UnescapeString(uri), err
}

func (d *dlna) query(ctx context.Context, name string, field *regexp.Regexp) (string, error) {
	body, err := d.action(ctx, 3*time.Second, name, "")
	if err != nil {
		return "", err
	}
	if m := field.FindStringSubmatch(body); m != nil {
		return m[1], nil
	}
	return "", because("playerGarbled", "%s: unclear answer", name)
}

func (d *dlna) action(ctx context.Context, timeout time.Duration, name, args string) (string, error) {
	envelope := `<?xml version="1.0" encoding="utf-8"?>` +
		`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body>` +
		`<u:` + name + ` xmlns:u="` + avTransport + `"><InstanceID>0</InstanceID>` + args + `</u:` + name + `></s:Body></s:Envelope>`
	body, err := d.do(ctx, timeout, http.MethodPost, d.controlURL, `"`+avTransport+"#"+name+`"`, []byte(envelope))
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return body, nil
}

func (d *dlna) do(ctx context.Context, timeout time.Duration, method, target, soapAction string, body []byte) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	if soapAction != "" {
		req.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
		req.Header["SOAPACTION"] = []string{soapAction}
	}
	resp, err := d.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		e := &playerError{status: resp.StatusCode}
		if m := errorCodeRe.FindStringSubmatch(string(data)); m != nil {
			e.code = m[1]
		}
		return "", e
	}
	return string(data), nil
}

// retry tries again: the first request to the TV sometimes gives “No route to host”.
func retry(ctx context.Context, attempts int, f func() error) error {
	for i := 1; ; i++ {
		err := f()
		if err == nil || i == attempts || ctx.Err() != nil {
			return err
		}
		if err := sleep(ctx, time.Second); err != nil {
			return err
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
