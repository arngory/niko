// Package exitlookup asks a lookup service which address a connection came from: the exit address of a profile, as the
// Android app (libcore.ExitAddress) and the desktop daemon (NikoService.ExitAddress) show it on the user's request.
package exitlookup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
)

// provider is a lookup service the exit address is asked of: HTTPS only, so the answer is the service's and the
// path to it shows nothing but its name.
type provider struct {
	url   string
	parse func(body []byte) (Answer, error)
}

// Answer is what the app shows: the address the service saw the connection from, its country and city when the
// service names them.
type Answer struct {
	Provider    string `json:"provider"`
	IP          string `json:"ip"`
	CountryCode string `json:"country_code,omitempty"`
	Country     string `json:"country,omitempty"`
	City        string `json:"city,omitempty"`
}

// providers by the ids the apps offer (after ThroneForAndroid's exit lookup, without its plain-HTTP one).
var providers = map[string]provider{
	// plain key=value lines; loc is the country's code
	"cloudflare": {"https://www.cloudflare.com/cdn-cgi/trace", func(body []byte) (Answer, error) {
		fields := map[string]string{}
		for _, line := range strings.Split(string(body), "\n") {
			if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
				fields[key] = value
			}
		}
		return Answer{IP: fields["ip"], CountryCode: fields["loc"]}, nil
	}},
	"ipinfo": {"https://ipinfo.io/json", func(body []byte) (Answer, error) {
		var r struct{ IP, Country, City string }
		err := json.Unmarshal(body, &r)
		return Answer{IP: r.IP, CountryCode: r.Country, City: r.City}, err
	}},
	"ipwho": {"https://ipwho.is/", func(body []byte) (Answer, error) {
		var r struct {
			Success     *bool  `json:"success"`
			Message     string `json:"message"`
			IP          string `json:"ip"`
			CountryCode string `json:"country_code"`
			Country     string `json:"country"`
			City        string `json:"city"`
		}
		if err := json.Unmarshal(body, &r); err != nil {
			return Answer{}, err
		}
		if r.Success != nil && !*r.Success {
			return Answer{}, fmt.Errorf("the service: %s", r.Message)
		}
		return Answer{IP: r.IP, CountryCode: r.CountryCode, Country: r.Country, City: r.City}, nil
	}},
	"ipapi-co": {"https://ipapi.co/json/", func(body []byte) (Answer, error) {
		var r struct {
			Error       bool   `json:"error"`
			Reason      string `json:"reason"`
			IP          string `json:"ip"`
			CountryCode string `json:"country_code"`
			Country     string `json:"country_name"`
			City        string `json:"city"`
		}
		if err := json.Unmarshal(body, &r); err != nil {
			return Answer{}, err
		}
		if r.Error {
			return Answer{}, fmt.Errorf("the service: %s", r.Reason)
		}
		return Answer{IP: r.IP, CountryCode: r.CountryCode, Country: r.Country, City: r.City}, nil
	}},
}

// Known is whether id is one of the lookup services.
func Known(id string) bool {
	_, ok := providers[id]
	return ok
}

// Lookup asks the service of id through client (its dials the profile's): the address the service saw and where it
// places it.
func Lookup(ctx context.Context, client *http.Client, id string) (Answer, error) {
	p, ok := providers[id]
	if !ok {
		return Answer{}, fmt.Errorf("no lookup service %q", id)
	}
	answer, err := lookup(ctx, client, p)
	if err != nil {
		return Answer{}, err
	}
	answer.Provider = id
	return answer, nil
}

func lookup(ctx context.Context, client *http.Client, p provider) (Answer, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err != nil {
		return Answer{}, err
	}
	// Go's own User-Agent: the service learns the address, not which app asked
	request.Header.Set("Accept", "application/json, text/plain")
	response, err := client.Do(request)
	if err != nil {
		return Answer{}, err
	}
	defer response.Body.Close()
	if response.StatusCode/100 != 2 {
		return Answer{}, fmt.Errorf("the service answered %s", response.Status)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if err != nil {
		return Answer{}, err
	}
	answer, err := p.parse(body)
	if err != nil {
		return Answer{}, err
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(answer.IP))
	if err != nil {
		return Answer{}, fmt.Errorf("the service named no address (%q)", answer.IP)
	}
	answer.IP = addr.Unmap().String()
	answer.CountryCode = strings.ToUpper(strings.TrimSpace(answer.CountryCode))
	if len(answer.CountryCode) != 2 {
		answer.CountryCode = ""
	}
	return answer, nil
}
