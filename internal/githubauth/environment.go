package githubauth

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/owainlewis/machinist/internal/forge"
)

// credentialHelper answers git with the token only for the job's own
// repository on the forge: the same protocol, the same host (with its port)
// and the same path, under the path the forge is served at.
const credentialHelper = `!f() { test "$1" = get || exit 0; protocol= host= path=; while IFS= read -r line; do case "$line" in protocol=*) protocol=${line#protocol=} ;; host=*) host=${line#host=} ;; path=*) path=${line#path=} ;; esac; done; scheme=${MACHINIST_FORGE_URL%%://*}; rest=${MACHINIST_FORGE_URL#*://}; forgehost=${rest%%/*}; prefix=${rest#"$forgehost"}; prefix=${prefix#/}; want=${prefix:+$prefix/}$MACHINIST_GITHUB_REPOSITORY; test -n "$scheme" && test "$protocol" = "$scheme" && test -n "$forgehost" && test "$host" = "$forgehost" && { test "$path" = "$want" || test "$path" = "$want.git"; } || exit 1; printf 'username=x-access-token\npassword=%s\n' "$GH_TOKEN"; }; f`

// Environment supplies process-scoped credentials for one repository on the
// forge. No credentials are written to Git configuration, command arguments,
// or remote URLs. The zero Site is github.com.
func Environment(site forge.Site, token, repository string) ([]string, error) {
	site = site.Resolved()
	if token == "" || strings.ContainsAny(token, "\r\n\x00") || !regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`).MatchString(repository) {
		return nil, fmt.Errorf("%s credentials require a token and owner/repository", site.Name())
	}
	for _, part := range strings.Split(repository, "/") {
		if part == "." || part == ".." {
			return nil, fmt.Errorf("invalid %s repository", site.Name())
		}
	}
	origin := site.Scheme() + "://" + site.Host()
	// A reset entry prevents falling back to broader credentials from user config.
	settings := [][2]string{
		{"credential.helper", ""}, {"credential.helper", credentialHelper}, {"credential." + origin + ".helper", ""}, {"credential." + origin + ".helper", credentialHelper}, {"credential.useHttpPath", "true"},
		{"http.extraHeader", ""}, {"http." + origin + "/.extraHeader", ""},
		{"url." + site.URL + "/.insteadOf", "git@" + site.Hostname() + ":"},
		{"url." + site.URL + "/.insteadOf", "ssh://git@" + site.Hostname() + "/"},
	}
	env := []string{"GH_TOKEN=" + token, "GITHUB_TOKEN=" + token}
	if site.IsGitHub() {
		env = append(env, "GH_HOST=github.com")
	}
	env = append(env, "MACHINIST_FORGE_KIND="+string(site.Kind), "MACHINIST_FORGE_URL="+site.URL, "MACHINIST_GITHUB_REPOSITORY="+repository, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS=", "GIT_CONFIG_COUNT="+strconv.Itoa(len(settings)))
	for i, pair := range settings {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, pair[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, pair[1]))
	}
	return env, nil
}
