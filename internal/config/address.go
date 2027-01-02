package config

import (
	"errors"
	"net/netip"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"go.klarlabs.de/mnemos/internal/dbaddress"
)

// AddressPart is one named part of where a value leads.
type AddressPart struct{ Name, Value string }

// errNotPlain is the one answer to everything the grammar does not hold.
var errNotPlain = errors.New("it is not a plain address")

// A project's address is text anyone may have written, so it is read by this
// grammar of ours before any library sees it. What the grammar holds, the
// client's own parser reads the same way (the Fuzz tests beside the stores).
const (
	hostPort = `(?P<host>[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)*\.?|\[[0-9A-Fa-f:.]+\])(?::(?P<port>[1-9][0-9]{0,4}))?`
	escaped  = `|%[0-9A-Fa-f]{2}`
)

var (
	webAddress    = regexp.MustCompile(`^(?P<scheme>https?)://` + hostPort + `(?P<path>/[A-Za-z0-9._~/-]*)?$`)
	serverAddress = regexp.MustCompile(`^(?P<scheme>postgres|postgresql|mysql|mariadb|libsql)://` +
		`(?:(?P<user>(?:[A-Za-z0-9._~-]` + escaped + `)*)(?::(?:[A-Za-z0-9._~!$&'()*+,;=-]` + escaped + `)*)?(?P<at>@))?` +
		hostPort + `(?:/(?P<path>[A-Za-z0-9_-]*))?(?:\?(?P<options>.*))?$`)
	fileAddress = regexp.MustCompile(`^(?P<scheme>sqlite|sqlite3|libsql)://(?P<path>/[^?#%]*)(?:\?(?P<options>.*))?$`)

	name = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	// addressOptions are the options that only name something or tighten, and
	// those that give up TLS to a database on this Mac.
	addressOptions = map[string]map[string]*regexp.Regexp{
		"sqlite":   {"namespace": name},
		"postgres": {"namespace": name, "sslmode": regexp.MustCompile(`^(require|verify-ca|verify-full|disable|prefer)$`), "tenant": regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)},
		"mysql":    {"namespace": name, "tls": regexp.MustCompile(`^true$`)},
		"libsql":   {"namespace": name, "authToken": regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)},
	}
)

// match returns the named parts of s, or nil.
func match(re *regexp.Regexp, s string) map[string]string {
	found := re.FindStringSubmatch(s)
	if found == nil {
		return nil
	}
	parts := map[string]string{}
	for i, group := range re.SubexpNames() {
		parts[group] = found[i]
	}
	return parts
}

// readOptions reads "a=b&c=d", each option allowed for its kind and once.
func readOptions(kind, query string) (map[string]string, bool) {
	out := map[string]string{}
	for _, option := range strings.FieldsFunc(query, func(r rune) bool { return r == '&' }) {
		key, value, _ := strings.Cut(option, "=")
		rule := addressOptions[kind][key]
		if _, twice := out[key]; twice || rule == nil || !rule.MatchString(value) {
			return nil, false
		}
		out[key] = value
	}
	return out, true
}

// localFile is the database file a store opens for an address, and whether the
// address is a plain one of a file.
func localFile(raw string) (string, bool) { return localFileOn(host.goos, raw) }

func localFileOn(goos, raw string) (string, bool) {
	path, query, ok := driveFile(goos, raw)
	if !ok {
		p := match(fileAddress, raw)
		if p == nil {
			return "", false
		}
		path, query = asOpened(goos, p["path"]), p["options"]
	}
	if strings.ContainsFunc(path, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return "", false
	}
	options, ok := readOptions("sqlite", query)
	if !ok {
		return "", false
	}
	// With a namespace of its own the store opens another file beside it.
	if ns := options["namespace"]; ns != "" && ns != "mnemos" {
		ext := filepath.Ext(path)
		path = strings.TrimSuffix(path, ext) + "_" + ns + ext
	}
	return path, true
}

// driveFile reads an address with a drive path of Windows, as the stores do.
// A share is not plain for a project's value, and neither is what a URL reading
// would change.
func driveFile(goos, raw string) (path, query string, ok bool) {
	scheme, rest, _ := strings.Cut(raw, "://")
	if scheme != "sqlite" && scheme != "sqlite3" && scheme != "libsql" {
		return "", "", false
	}
	path, query, ok = dbaddress.File(goos, rest)
	if !ok || strings.HasPrefix(path, `\\`) || strings.ContainsAny(path, "#%") {
		return "", "", false
	}
	return path, query, true
}

// DatabaseFile is the file a store opens for a plain address of one, as written:
// nothing is looked at.
func DatabaseFile(address string) (string, bool) { return localFile(address) }

// ReadAddress says where an address leads, the host first, or that it is not a
// plain one. Passwords are never among the parts.
func ReadAddress(raw string) ([]AddressPart, error) {
	if raw == "memory://" {
		return []AddressPart{{"kept", "in memory"}}, nil
	}
	if file, ok := localFile(raw); ok {
		return []AddressPart{{"file", file}}, nil
	}
	p := match(webAddress, raw)
	if p == nil {
		p = match(serverAddress, raw)
	}
	if p == nil {
		return nil, errNotPlain
	}
	scheme, port, host := p["scheme"], p["port"], p["host"]
	if inner, bracketed := strings.CutPrefix(host, "["); bracketed {
		host = strings.TrimSuffix(inner, "]")
		if ip, err := netip.ParseAddr(host); err != nil || !ip.Is6() {
			return nil, errNotPlain
		}
	}
	kind := map[string]string{"postgresql": "postgres", "mariadb": "mysql"}[scheme]
	if kind == "" {
		kind = scheme
	}
	options, ok := readOptions(kind, p["options"])
	if !ok {
		return nil, errNotPlain
	}
	tls, ok := transportSecurity(kind, scheme, host, options)
	if !ok {
		return nil, errNotPlain
	}
	if port == "" {
		port = map[string]string{"http": "80", "https": "443", "postgres": "5432", "mysql": "3306", "libsql": "443"}[kind] + " (the default)"
	} else if n, err := strconv.Atoi(port); err != nil || n > 65535 {
		return nil, errNotPlain
	}
	out := []AddressPart{{"host", host}, {"scheme", scheme}, {"port", port}}
	database := p["path"]
	if kind == "mysql" {
		// The store takes the namespace, then the path, as the database.
		for _, named := range []string{options["namespace"], database, "mnemos"} {
			if named != "" {
				database = named
				break
			}
		}
		if !name.MatchString(database) {
			return nil, errNotPlain
		}
	}
	if database != "" {
		what := "path"
		if kind == "postgres" || kind == "mysql" {
			what = "database"
		}
		out = append(out, AddressPart{what, database})
	}
	for _, key := range []string{"namespace", "tenant", "sslmode", "tls", "authToken"} {
		if value := options[key]; value != "" {
			if key == "authToken" {
				value = "(not shown)"
			}
			out = append(out, AddressPart{key, value})
		}
	}
	out = append(out, AddressPart{"TLS", tls})
	if p["at"] != "" {
		out = append(out, AddressPart{"sign-in", "a user name or password is in it (not shown)"})
	}
	return out, nil
}

// transportSecurity says whether what is sent is encrypted. A database on
// another machine needs TLS asked for: both drivers would otherwise send in
// plain text, at once or when the server offers nothing else.
func transportSecurity(kind, scheme, host string, options map[string]string) (string, bool) {
	local := host == "127.0.0.1" || host == "::1" || host == "localhost"
	switch kind {
	case "postgres":
		switch options["sslmode"] {
		case "require":
			return "required; the server's certificate is not checked", true
		case "verify-ca":
			return "required, certificate checked against its authority", true
		case "verify-full":
			return "required, certificate and name checked", true
		case "disable":
			return "off", local
		}
		return "only if the server offers it", local
	case "mysql":
		if options["tls"] == "true" {
			return "required, certificate and name checked", true
		}
		return "off, sent in plain text", local
	}
	if scheme == "http" {
		return "off, sent in plain text", true
	}
	return "on, the certificate is checked", true
}
