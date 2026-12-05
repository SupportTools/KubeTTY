package auth

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/supporttools/KubeTTY/server/internal/auth"
	"github.com/supporttools/KubeTTY/server/internal/shared/util"

	log "github.com/sirupsen/logrus"
)

// CLIAdminsEntry in AUTH_CLI_ALLOW admits every admin-role user.
const CLIAdminsEntry = "admins"

// CLIAllowlist is who may use the CLI device login and SSH routes.
// The zero value admits nobody, which keeps those routes off.
type CLIAllowlist struct {
	admins bool
	names  map[string]bool
}

// ParseCLIAllowlist parses AUTH_CLI_ALLOW: comma-separated "admins",
// GitHub logins and local usernames, matched case-insensitively.
func ParseCLIAllowlist(spec string) (CLIAllowlist, error) {
	a := CLIAllowlist{names: map[string]bool{}}
	for _, item := range strings.Split(spec, ",") {
		item = strings.TrimSpace(item)
		switch {
		case item == "":
		case strings.EqualFold(item, CLIAdminsEntry):
			a.admins = true
		case len(item) > MaxUsernameLength || !UsernameRegex.MatchString(item):
			return CLIAllowlist{}, fmt.Errorf("AUTH_CLI_ALLOW entry %q: invalid username", item)
		default:
			a.names[strings.ToLower(item)] = true
		}
	}
	return a, nil
}

func (a CLIAllowlist) Enabled() bool {
	return a.admins || len(a.names) > 0
}

// Allows checks a user from RequireAuth, before RestrictUsers has marked it,
// so restricted names a local account must not count as an admin.
func (a CLIAllowlist) Allows(u *User, restricted map[string]string) bool {
	if u == nil {
		return false
	}
	local := u.GitHubLogin == ""
	name := u.GitHubLogin
	if local {
		name = u.Username
	}
	if a.names[strings.ToLower(name)] {
		return true
	}
	isRestricted := local && restricted[u.Username] != ""
	return a.admins && u.Role == auth.RoleAdmin && !u.Restricted && !isRestricted
}

// RequireCLIAccess must run after RequireAuth and before RestrictUsers. It
// answers 404 to users outside the allowlist, restricted users included.
func RequireCLIAccess(allow CLIAllowlist, restricted map[string]string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user := UserFromContext(r.Context())
			if !allow.Allows(user, restricted) {
				fields := log.Fields{"path": r.URL.Path}
				if user != nil {
					fields["username"] = user.Username
				}
				log.WithFields(fields).Info("auth/cli: user not on the CLI allowlist")
				WriteNotFound(w)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// WriteNotFound is the 404 for CLI routes that are off or hidden.
func WriteNotFound(w http.ResponseWriter) {
	_ = util.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
}
