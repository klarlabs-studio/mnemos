package config

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5/pgconn"
)

// AddressPart is one named part of where a value leads.
type AddressPart struct{ Name, Value string }

// ReadAddress takes an address apart with the parser the client connects with,
// the host first. It refuses one that a person and the parser could read
// differently, so that what is confirmed is what is contacted. Passwords are
// never among the parts, and an error never repeats the address.
func ReadAddress(raw string) ([]AddressPart, error) {
	switch {
	case strings.ContainsFunc(raw, func(r rune) bool { return r == ' ' || r == '\\' || !unicode.IsPrint(r) }):
		return nil, errors.New("it holds a space, a backslash or a character that does not show")
	case strings.Contains(raw, "#"):
		return nil, errors.New("it holds a #, after which nothing is sent")
	case strings.Count(raw, "@") > 1:
		return nil, errors.New("it holds more than one @")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("it cannot be read as an address")
	}
	again, err := url.Parse(u.String())
	if err != nil || again.Scheme != u.Scheme || again.Host != u.Host || again.Path != u.Path ||
		again.RawQuery != u.RawQuery || again.User.String() != u.User.String() {
		return nil, errors.New("it does not read the same twice")
	}
	if strings.Contains(raw, "@") && u.User == nil {
		return nil, errors.New("it has an @ that does not end a user name")
	}
	switch u.Scheme {
	case "sqlite", "sqlite3":
		return []AddressPart{{"file", u.Host + u.Path + u.Opaque}}, nil
	case "memory":
		return []AddressPart{{"kept", "in memory"}}, nil
	case "libsql":
		if u.Host == "" {
			return []AddressPart{{"file", u.Path}}, nil
		}
	case "postgres", "postgresql":
		return readPostgres(raw)
	case "http", "https", "mysql", "mariadb":
	default:
		return nil, errors.New("its scheme is none that is used here")
	}
	if u.Hostname() == "" {
		return nil, errors.New("it names no host")
	}
	if err := plainHost(u.Hostname()); err != nil {
		return nil, err
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443", "mysql": "3306", "mariadb": "3306", "libsql": "443"}[u.Scheme] + " (the default)"
	}
	out := []AddressPart{{"host", u.Hostname()}, {"scheme", u.Scheme}, {"port", port}}
	if p := u.EscapedPath(); p != "" {
		out = append(out, AddressPart{"path", p})
	}
	if u.RawQuery != "" {
		var names []string
		for name := range u.Query() {
			names = append(names, name)
		}
		slices.Sort(names)
		out = append(out, AddressPart{"query", "set: " + strings.Join(names, ", ") + " (values not shown)"})
	}
	if u.User != nil {
		out = append(out, AddressPart{"sign-in", "a user name or password is in it (not shown)"})
	}
	return out, nil
}

// readPostgres reads a database address as the driver does: its parameters can
// name another host than the one in front.
func readPostgres(raw string) ([]AddressPart, error) {
	cfg, err := pgconn.ParseConfig(raw)
	if err != nil {
		return nil, errors.New("the database driver cannot read it")
	}
	hosts := []string{net(cfg.Host, cfg.Port)}
	for _, f := range cfg.Fallbacks {
		if h := net(f.Host, f.Port); !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	if err := plainHost(cfg.Host); err != nil {
		return nil, err
	}
	out := []AddressPart{{"host", cfg.Host}, {"scheme", "postgres"}, {"port", strconv.Itoa(int(cfg.Port))}, {"path", "/" + cfg.Database}}
	if len(hosts) > 1 {
		out = append(out, AddressPart{"or", strings.Join(hosts[1:], ", ")})
	}
	return out, nil
}

func net(host string, port uint16) string { return fmt.Sprintf("%s:%d", host, port) }

// plainHost refuses a host that can pass for another one.
func plainHost(host string) error {
	if strings.ContainsFunc(host, func(r rune) bool { return r > unicode.MaxASCII || r == '%' }) {
		return errors.New("its host has characters that can pass for others; write it in its xn-- form")
	}
	return nil
}
