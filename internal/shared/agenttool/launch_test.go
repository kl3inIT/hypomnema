package agenttool

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/devicetool"
)

// fakeTool makes this test binary stand in for a tool: installed under a
// tool's name, it prints the token it was given and its arguments, and ends
// with the code the last argument names.
const fakeTool = "AGENTTOOL_TEST_FAKE"

func TestMain(m *testing.M) {
	if os.Getenv(fakeTool) == "" {
		os.Exit(m.Run())
	}

	// The stand-in is installed under the tool's own name, which says whose variables to print.
	def, _ := Named(filepath.Base(os.Args[0]))

	fmt.Printf("token=%s key=%q args=%s\n", os.Getenv(def.TokenEnv), os.Getenv(EnvKey),
		strings.Join(os.Args[1:], " "))

	if def.ClientEnv != "" {
		fmt.Printf("client=%s brand=%s\n", os.Getenv(def.ClientEnv), os.Getenv("LARKSUITE_CLI_BRAND"))
	}

	if def.UserTokenEnv != "" {
		fmt.Printf("user=%s identity=%s default=%q\n", os.Getenv(def.UserTokenEnv), os.Getenv(def.IdentityEnv),
			os.Getenv("LARKSUITE_CLI_DEFAULT_AS"))
	}

	if def.HostEnv != "" {
		glabProxy, hasGlabProxy := os.LookupEnv("GLAB_PROXY")
		fmt.Printf("host=%s access=%q glabproxy=%q/%t\n", os.Getenv(def.HostEnv), os.Getenv("GITLAB_ACCESS_TOKEN"),
			glabProxy, hasGlabProxy)
	}

	if def.CAEnv != "" {
		_, bundleErr := os.Stat(os.Getenv(def.CAEnv)) //nolint:gosec // G703: a stand-in reads what it was given.
		profile, hasProfile := os.LookupEnv("AWS_PROFILE")
		fmt.Printf("secret=%s profile=%q/%t bundle=%t config=%s\n", os.Getenv("AWS_SECRET_ACCESS_KEY"), profile,
			hasProfile, bundleErr == nil, os.Getenv("AWS_CONFIG_FILE"))
	}

	// A tool is given a proxy on loopback and a certificate file, and reaches a host through them.
	proxy := os.Getenv("HTTPS_PROXY")
	_, caErr := os.Stat(os.Getenv("SSL_CERT_FILE")) //nolint:gosec // G703: a stand-in reads what it was given.

	fmt.Printf("proxy=%t ca=%t connect=%s\n", strings.HasPrefix(proxy, "http://127.0.0.1:"), caErr == nil,
		connect(strings.TrimPrefix(proxy, "http://"), "gmail.googleapis.com:443"))

	if len(os.Args) > 1 && os.Args[len(os.Args)-1] == "fail" {
		os.Exit(3)
	}

	os.Exit(0)
}

// connect asks a proxy for a connection to host and returns the status it
// answered with.
func connect(proxy, host string) string {
	dialer := net.Dialer{Timeout: 5 * time.Second}

	conn, err := dialer.DialContext(context.Background(), "tcp", proxy)
	if err != nil {
		return "unreachable"
	}
	defer conn.Close() //nolint:errcheck // a stand-in's connection

	_, _ = fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", host, host)

	line, _ := bufio.NewReader(conn).ReadString('\n')
	if fields := strings.Fields(line); len(fields) > 1 {
		return fields[1]
	}

	return "nothing"
}

// controlPlane stands in for the agent API: the accounts this agent may use,
// and a token for each.
type controlPlane struct {
	srv      *httptest.Server
	accounts []Connection
	calls    []string
}

func newControlPlane(t *testing.T, accounts ...Connection) *controlPlane {
	t.Helper()

	c := &controlPlane{accounts: accounts}
	mux := http.NewServeMux()

	mux.HandleFunc("GET "+PathConnections, func(w http.ResponseWriter, r *http.Request) {
		c.calls = append(c.calls, "connections "+r.URL.Query().Get("integration"))

		if r.Header.Get("Authorization") != "Bearer the-agents-key" {
			w.WriteHeader(http.StatusUnauthorized)
			refusal := map[string]string{"message": "the agent's credential no longer works"}
			if err := json.NewEncoder(w).Encode(refusal); err != nil {
				t.Error(err)
			}

			return
		}

		list := ConnectionList{Data: c.accounts}

		if err := json.NewEncoder(w).Encode(list); err != nil {
			t.Error(err)
		}
	})
	mux.HandleFunc("POST "+PathToken, func(w http.ResponseWriter, r *http.Request) {
		var asked TokenRequest

		_ = json.NewDecoder(r.Body).Decode(&asked)
		c.calls = append(c.calls, "token "+asked.Integration+":"+asked.Label)

		for _, a := range c.accounts {
			if a.Label == asked.Label {
				answer := TokenResponse{
					AccessToken: "ya29.fresh-for-" + asked.Label, ExpiresAt: time.Now().Add(time.Hour),
				}
				if asked.Integration == "lark" {
					answer.ClientID = "cli_a1b2"
				}

				//nolint:gosec // A made-up token, which is what this stand-in answers with.
				if err := json.NewEncoder(w).Encode(answer); err != nil {
					t.Error(err)
				}

				return
			}
		}

		w.WriteHeader(http.StatusForbidden)
		refusal := map[string]string{"message": "this agent was not given google:" + asked.Label}
		if err := json.NewEncoder(w).Encode(refusal); err != nil {
			t.Error(err)
		}
	})

	mux.HandleFunc("GET "+PathCA, func(w http.ResponseWriter, _ *http.Request) {
		c.calls = append(c.calls, "certificate")
		_, _ = io.WriteString(w, "-----BEGIN CERTIFICATE-----\nbm90IGEgcmVhbCBvbmU=\n-----END CERTIFICATE-----\n")
	})
	// The stand-in opens no stream: it records what the bridge asked for and refuses in words.
	mux.HandleFunc("GET "+PathTunnel, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		c.calls = append(c.calls, strings.TrimSpace(fmt.Sprintf("tunnel %s:%s %s %s", q.Get(QueryIntegration),
			q.Get(QueryLabel), q.Get(QueryHost), q.Get(QueryChat))))

		status, message := http.StatusForbidden, "the stand-in opens no stream"
		if r.Header.Get("Authorization") != "Bearer the-agents-key" {
			status, message = http.StatusUnauthorized, "the agent's credential no longer works"
		}

		w.WriteHeader(status)
		if err := json.NewEncoder(w).Encode(map[string]string{"message": message}); err != nil {
			t.Error(err)
		}
	})

	c.srv = httptest.NewServer(mux)
	t.Cleanup(c.srv.Close)

	return c
}

// installed puts the stand-in where the pinned gws would be.
func installed(t *testing.T) string {
	t.Helper()

	return installedAs(t, GoogleWorkspaceCLI())
}

// installedAs puts the stand-in where a pinned tool would be.
func installedAs(t *testing.T, def Def) string {
	t.Helper()

	if runtime.GOOS == "windows" {
		t.Skip("a tool is a file without an extension, which Windows does not run; nodes are Linux")
	}

	home := t.TempDir()
	target := ToolPath(home, def.Name, def.Version)

	require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o700))

	self, err := os.ReadFile(os.Args[0]) //nolint:gosec // this test's own binary
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(target, self, 0o700)) //nolint:gosec // a command, run by this test

	t.Setenv(fakeTool, "1")

	return home
}

func (c *controlPlane) launcher(home string, out io.Writer) Launcher {
	return Launcher{URL: c.srv.URL, Key: "the-agents-key", ToolsHome: home, Stdout: out, Stderr: out}
}

// Scenario: an agent given one Google account runs gws, whose Integration
// goes through the service proxy. The launcher asks which account and runs
// the real tool with the agent's own arguments, a placeholder where a token
// would be, and a proxy on loopback that carries the tool's connection to the
// control plane with the agent's key, the account and, for a coordinator, its
// chat. No token is asked for. The tool does not get the agent's key, what
// the control plane refuses is said once in its own words, and the tool's
// exit code is the launcher's.
func TestTheLauncherRunsAProxiedToolWithAPlaceholderAndABridge(t *testing.T) {
	home := installed(t)
	c := newControlPlane(t, Connection{Label: "work", Account: "owner@example.com"})

	var out, errs bytes.Buffer

	t.Setenv(EnvKey, "the-agents-key")
	t.Setenv("HTTPS_PROXY", "http://proxy.of.the.agent.example:3128")

	launcher := c.launcher(home, &out)
	launcher.Stderr, launcher.Chat = &errs, "cht_1"

	require.NoError(t, launcher.Run(t.Context(), "gws", []string{"gmail", "+triage"}))
	assert.Equal(t, "token="+Placeholder+" key=\"\" args=gmail +triage\nproxy=true ca=true connect=502\n", out.String())
	assert.Equal(t, []string{"connections google", "certificate", "tunnel google:work gmail.googleapis.com:443 cht_1"},
		c.calls)
	assert.Equal(t, "hypomnema: the stand-in opens no stream\n", errs.String())

	leftovers, err := filepath.Glob(filepath.Join(os.TempDir(), "hypomnema-proxy-ca-*.pem"))
	require.NoError(t, err)
	assert.Empty(t, leftovers, "the certificate file is removed when the tool ends")

	out.Reset()

	err = c.launcher(home, &out).Run(t.Context(), "gws", []string{"gmail", "fail"})

	var exit *ExitError
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, 3, exit.Code)
}

// Scenario (issue #617): a Bot reads Search Console, which gws's own list of services does not know, with curl.
// `tool run google -- <command>` runs the command it names as gws is run: through the proxy of the Google account
// it was given, with the placeholder and without the agent's key; the command's own arguments, an --account among
// them, are passed as they are, and its exit code is the launcher's. Without "--", or for an integration Hypomnema
// does not run, nothing runs and the agent is told how to call it.
func TestTheLauncherRunsACommandThroughAnIntegrationsProxy(t *testing.T) {
	c := newControlPlane(t, Connection{Label: "beyondpilot", Account: "team@example.com"})
	t.Setenv(fakeTool, "1")
	t.Setenv(EnvKey, "the-agents-key")

	var out, errs bytes.Buffer

	launcher := c.launcher(t.TempDir(), &out)
	launcher.Stderr = &errs

	require.NoError(t, launcher.Run(t.Context(), RunCommand,
		[]string{"google", "--account", "beyondpilot", "--", os.Args[0], "--account", "x"}))
	assert.Equal(t, "token= key=\"\" args=--account x\nproxy=true ca=true connect=502\n", out.String())
	assert.Equal(t, []string{"connections google", "certificate", "tunnel google:beyondpilot gmail.googleapis.com:443"},
		c.calls)

	err := launcher.Run(t.Context(), RunCommand, []string{"google", "--", os.Args[0], "fail"})

	var exit *ExitError
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, 3, exit.Code)

	for _, args := range [][]string{
		nil, {"google"}, {"google", "curl"}, {"google", "--"}, {"google", "curl", "--", "x"}, {"bitbucket", "--", "curl"},
	} {
		c.calls = nil

		require.Error(t, launcher.Run(t.Context(), RunCommand, args), "%q", args)
		assert.Empty(t, c.calls, "%q runs nothing", args)
	}
}

// Scenario: an agent given two Lark accounts, each an app of its own (issue
// #311), runs lark-cli as "report". Lark's tool will not run on a token alone:
// the launcher also gives it the id of that account's app, which the control
// plane tells with each account, and the brand it is always run with. Like
// every tool it holds a placeholder and goes through the proxy; no token is
// asked for.
func TestTheLauncherGivesLarksToolTheAppOfTheAccountBesideThePlaceholder(t *testing.T) {
	// A person's token left in the agent's environment would make lark-cli act as that person (issue #468).
	t.Setenv("LARKSUITE_CLI_USER_ACCESS_TOKEN", "u-left-behind")
	t.Setenv("LARKSUITE_CLI_DEFAULT_AS", "user")

	home := installedAs(t, LarkCLI())
	c := newControlPlane(t, Connection{Label: "work", Account: "Hypomnema", ClientID: "cli_a1b2"},
		Connection{Label: "report", Account: "Superset Report", ClientID: "cli_report"})

	var out bytes.Buffer

	require.NoError(t, c.launcher(home, &out).Run(t.Context(), "lark-cli",
		[]string{"--account", "report", "calendar", "+agenda"}))
	assert.Equal(t, "token="+Placeholder+" key=\"\" args=calendar +agenda\nclient=cli_report brand=lark\n"+
		"user= identity=bot default=\"\"\n"+
		"proxy=true ca=true connect=502\nhypomnema: the stand-in opens no stream\n", out.String(),
		"an app's account acts as the app only")
	assert.Equal(t, []string{"connections lark", "certificate", "tunnel lark:report gmail.googleapis.com:443"}, c.calls)
}

// Scenario: the main Bot, on the owner's turn, runs lark-cli as "me", the
// owner's own sign-in through the app work (issue #468). The control plane
// lists it as a user's account; the launcher gives the placeholder as a
// person's token, not an app's, with the app's id, and holds lark-cli to
// acting as the user, so it never falls back to the app on its own. The
// tunnel is opened for lark:me, whose token the proxy puts in.
func TestTheLauncherGivesLarksToolTheOwnersSignInAsAUser(t *testing.T) {
	home := installedAs(t, LarkCLI())
	c := newControlPlane(t, Connection{Label: "work", Account: "Hypomnema", ClientID: "cli_a1b2"},
		Connection{Label: "me", Account: "The Owner", ClientID: "cli_a1b2", User: true})

	var out bytes.Buffer

	require.NoError(t, c.launcher(home, &out).Run(t.Context(), "lark-cli",
		[]string{"--account", "me", "im", "+chat-search"}))
	assert.Equal(t, "token= key=\"\" args=im +chat-search\nclient=cli_a1b2 brand=lark\n"+
		"user="+Placeholder+" identity=user default=\"\"\n"+
		"proxy=true ca=true connect=502\nhypomnema: the stand-in opens no stream\n", out.String())
	assert.Equal(t, []string{"connections lark", "certificate", "tunnel lark:me gmail.googleapis.com:443"}, c.calls)
}

// Scenario: an agent given an AWS role runs the AWS CLI (issue #331). It
// holds placeholders for a key, trusts the proxy's certificate through the
// variable it reads, and runs without the profile the agent's machine names:
// the CLI refuses an empty one, so it is taken away. No file of the machine's
// own configuration is read.
func TestTheLauncherRunsTheAWSCLIWithPlaceholdersAndNoProfile(t *testing.T) {
	home := installedAs(t, AWSCLI())
	c := newControlPlane(t, Connection{Label: "main-read", Account: "123456789012"})
	t.Setenv("AWS_PROFILE", "the-machines-own")

	var out bytes.Buffer

	require.NoError(t, c.launcher(home, &out).Run(t.Context(), "aws", []string{"sts", "get-caller-identity"}))
	assert.Equal(t, "token="+Placeholder+" key=\"\" args=sts get-caller-identity\n"+
		"secret="+Placeholder+" profile=\"\"/false bundle=true config=/dev/null\n"+
		"proxy=true ca=true connect=502\nhypomnema: the stand-in opens no stream\n", out.String())
}

// Scenario: an agent given two accounts must name one; the flag that names
// it is the launcher's and does not reach the tool. An account the agent was
// not given is refused in the control plane's own words, and nothing runs.
func TestTheLauncherActsAsTheAccountThatIsNamed(t *testing.T) {
	home := installed(t)
	c := newControlPlane(t,
		Connection{Label: "work", Account: "owner@example.com"}, Connection{Label: "personal", Account: "me@example.com"})

	var out bytes.Buffer

	err := c.launcher(home, &out).Run(t.Context(), "gws", []string{"calendar", "+agenda"})
	require.ErrorContains(t, err, "several google accounts")
	require.ErrorContains(t, err, "work (owner@example.com), personal (me@example.com)")
	assert.Empty(t, out.String(), "nothing ran")

	require.NoError(t, c.launcher(home, &out).Run(t.Context(), "gws",
		[]string{"--account", "personal", "calendar", "+agenda"}))
	assert.Contains(t, c.calls, "tunnel google:personal gmail.googleapis.com:443")
	assert.Contains(t, out.String(), "args=calendar +agenda\n")

	out.Reset()
	require.NoError(t, c.launcher(home, &out).Run(t.Context(), "gws", []string{"drive", "--account=work", "files"}))
	assert.Contains(t, c.calls, "tunnel google:work gmail.googleapis.com:443")
	assert.Contains(t, out.String(), "args=drive files\n")

	out.Reset()

	err = c.launcher(home, &out).Run(t.Context(), "gws", []string{"--account", "boss", "gmail"})
	require.ErrorContains(t, err, "this agent was not given google:boss")
	assert.Empty(t, out.String())
}

// Scenario: what the launcher says when it cannot run a tool, each in words
// the agent can act on or pass to the owner.
func TestTheLauncherSaysWhatIsMissing(t *testing.T) {
	t.Parallel()

	none := newControlPlane(t)

	for name, tc := range map[string]struct {
		launcher Launcher
		tool     string
		args     []string
		want     string
	}{
		"a tool Hypomnema does not have": {none.launcher("home", io.Discard), "himalaya", nil, "not a tool Hypomnema provides"},
		"an agent that was not set up":   {Launcher{}, "gws", nil, EnvURL},
		"no account given":               {none.launcher("home", io.Discard), "gws", []string{"gmail"}, "was given no google account"},
		"the flag without a label":       {none.launcher("home", io.Discard), "gws", []string{"gmail", "--account"}, "needs the account's label"},
		"a key that no longer works": {
			Launcher{URL: none.srv.URL, Key: "an-old-key", ToolsHome: "home"}, "gws", []string{"gmail"},
			"the agent's credential no longer works",
		},
		"a control plane that is not there": {
			Launcher{URL: "http://127.0.0.1:1", Key: "k", ToolsHome: "home"}, "gws", []string{"gmail"},
			"the control plane could not be reached",
		},
	} {
		err := tc.launcher.Run(t.Context(), tc.tool, tc.args)
		require.ErrorContains(t, err, tc.want, name)

		var exit *ExitError
		assert.NotErrorAs(t, err, &exit, name)
		assert.NotContains(t, err.Error(), "the-agents-key", name)
	}
}

// Scenario: a node prepares a Dispatch that may use a Google account. The
// script named gws is first on the worker's PATH and runs the node's
// launcher; the worker's first message names the account and the command.
// No guide is written: it is a skill of the offer (issue #536). A Dispatch
// that uses no account gets nothing.
func TestANodePreparesADispatchForItsAccounts(t *testing.T) {
	t.Parallel()

	home := t.TempDir()

	env, err := ForDispatch(home, "/opt/hypomnema-node", "https://cp.example", nil, "", "/usr/bin")
	require.NoError(t, err)
	assert.Empty(t, env)

	_, err = ForDispatch(home, "/opt/hypomnema-node", "https://cp.example", []string{"google:work"}, "", "/usr/bin")
	require.ErrorContains(t, err, "no key")

	env, err = ForDispatch(home, "/opt/it's/hypomnema-node", "https://cp.example", []string{"google:work"}, "the-key",
		"/usr/bin")
	require.NoError(t, err)

	place := Place{Home: home}
	assert.Equal(t, "PATH="+place.Bin()+string(os.PathListSeparator)+"/usr/bin", env[0], "before the worker's PATH")
	assert.Contains(t, env, EnvURL+"=https://cp.example")
	assert.Contains(t, env, EnvKey+"=the-key")
	assert.Contains(t, env, EnvTools+"="+home)

	script, err := os.ReadFile(filepath.Join(place.Bin(), "gws"))
	require.NoError(t, err)
	assert.Contains(t, string(script), `exec '/opt/it'\''s/hypomnema-node' tool gws "$@"`)
	assert.NoDirExists(t, filepath.Join(home, "skills", "google-workspace"), "the guide comes with the offer")

	brief := Brief([]string{"google:work", "google:personal"})
	assert.Contains(t, brief, "google:work, google:personal")
	assert.Contains(t, brief, "`gws` command is on your PATH and already signed in")
	assert.Contains(t, brief, "gws --account <label>")
	assert.NotContains(t, brief, "guide.md")
	assert.Empty(t, Brief(nil))
}

// Scenario: a Dispatch is given the phone (issue #417) and no account. The
// node prepares nothing for it, since its tools are the worker's own; the
// rules that matter most are the phone's line of the "Tools" block (issue
// #789), not the account brief, which is empty.
func TestANodePreparesADispatchForThePhone(t *testing.T) {
	t.Parallel()

	assert.Empty(t, Brief(nil))

	block := ToolGuide([]string{devicetool.Screen})
	assert.Contains(t, block, "- Phone: ")
	assert.Contains(t, block, "device_screen before each action")
	assert.Contains(t, block, "Sign in only with a password or code the owner gave you")
	assert.Contains(t, block, "never buy or pay")
}

// Scenario: a Dispatch is given a Superset account (issue #536). Its tools
// are the control plane's superset_* tools, so no script is written, and the
// first message names the tools.
func TestANodePreparesADispatchForSuperset(t *testing.T) {
	t.Parallel()

	home := t.TempDir()

	_, err := ForDispatch(home, "/opt/hypomnema-node", "https://cp.example", []string{"superset:vmaps"}, "the-key",
		"/usr/bin")
	require.NoError(t, err)
	assert.NoDirExists(t, Place{Home: home}.Bin(), "Superset has no command of its own")

	brief := Brief([]string{"superset:vmaps"})
	assert.Contains(t, brief, "Accounts you may use for this task: superset:vmaps.")
	assert.Contains(t, brief, "superset_* tools")
	assert.NotContains(t, brief, "guide.md")
	assert.NotContains(t, brief, "PATH")
}

// Scenario: a Run is given the git host's Connection github.com:default, which a Bot reads GitHub with (issue
// #685). The worker reaches GitHub with its Dispatch's own GH_TOKEN: no gh script is put before its own gh, and its
// first message does not name one.
func TestAWorkerKeepsItsOwnGhForAGitHostsConnection(t *testing.T) {
	t.Parallel()

	home := t.TempDir()

	env, err := ForDispatch(home, "/opt/hypomnema-node", "https://cp.example", []string{"github.com:default"}, "",
		"/usr/bin")
	require.NoError(t, err)
	assert.Empty(t, env)
	assert.NoFileExists(t, filepath.Join(Place{Home: home}.Bin(), "gh"))
	assert.NotContains(t, Brief([]string{"github.com:default"}), "`gh` command")
}

// Scenario: a Bot given accounts of two GitLab hosts, gitlab.com and a company's server (issue #740), runs glab.
// glab is for every GitLab host: the launcher asks for the accounts of all of them, and runs glab on the host of
// the account named, as host:label or as a label only one host has, with GITLAB_HOST set to it, the placeholder as
// GITLAB_TOKEN, and its stream opened for that host's Connection. The agent's own GitLab variables are taken away.
// With several and none named, or a label two hosts have, nothing runs and the agent is told the accounts.
func TestGlabActsOnTheHostOfTheAccountItIsGiven(t *testing.T) {
	home := installedAs(t, GitLabCLI())
	c := newControlPlane(t,
		Connection{Label: "default", Account: "bot", Host: "git.example.com"},
		Connection{Label: "default", Account: "bot", Host: "gitlab.com"},
		Connection{Label: "work", Account: "bot", Host: "gitlab.com"})

	t.Setenv("GITLAB_ACCESS_TOKEN", "glpat-left-behind")
	t.Setenv("GITLAB_HOST", "elsewhere.example")
	// glab prefers GLAB_PROXY to HTTPS_PROXY: one left in the agent's environment would take it past the bridge.
	t.Setenv("GLAB_PROXY", "http://127.0.0.1:9")

	var out bytes.Buffer

	require.NoError(t, c.launcher(home, &out).Run(t.Context(), "glab",
		[]string{"--account", "git.example.com:default", "mr", "list"}))
	assert.Equal(t, "token="+Placeholder+" key=\"\" args=mr list\nhost=git.example.com access=\"\" glabproxy=\"\"/false\n"+
		"proxy=true ca=true connect=502\nhypomnema: the stand-in opens no stream\n", out.String())
	assert.Equal(t, []string{
		"connections gitlab", "certificate", "tunnel git.example.com:default gmail.googleapis.com:443",
	}, c.calls)

	out.Reset()
	c.calls = nil

	require.NoError(t, c.launcher(home, &out).Run(t.Context(), "glab", []string{"--account", "work", "issue", "list"}))
	assert.Contains(t, out.String(), "host=gitlab.com")
	assert.Contains(t, c.calls, "tunnel gitlab.com:work gmail.googleapis.com:443")

	for _, args := range [][]string{{"mr", "list"}, {"--account", "default", "mr", "list"}} {
		c.calls = nil

		err := c.launcher(home, &out).Run(t.Context(), "glab", args)
		require.Error(t, err, "%q", args)
		assert.Contains(t, err.Error(), "git.example.com:default, gitlab.com:default", "%q", args)
		assert.Equal(t, []string{"connections gitlab"}, c.calls, "%q runs nothing", args)
	}

	err := c.launcher(home, &out).Run(t.Context(), "glab", []string{"--account", "gitlab.com:nobody", "mr", "list"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "was not given gitlab.com:nobody")
}

// Scenario: glab is pinned as gh is (issue #740): for Bots only, a release with its checksum for each system, the
// token as a placeholder and every other way to a credential or another host taken away.
func TestGlabIsPinnedForBotsOnly(t *testing.T) {
	t.Parallel()

	def, ok := Named("glab")
	require.True(t, ok)
	assert.Equal(t, "1.130.0", def.Version)
	assert.True(t, def.BotsOnly)
	assert.Equal(t, "gitlab", def.HostKind)
	assert.Equal(t, "GITLAB_TOKEN", def.TokenEnv)
	assert.Equal(t, "GITLAB_HOST", def.HostEnv)
	assert.Contains(t, def.Env, "GLAB_CHECK_UPDATE=false")
	assert.Contains(t, def.Env, "GLAB_SEND_TELEMETRY=false")
	assert.Subset(t, def.Unset, []string{"GITLAB_TOKEN", "GITLAB_ACCESS_TOKEN", "OAUTH_TOKEN", "GITLAB_HOST"})

	for _, system := range []string{"linux/amd64", "linux/arm64"} {
		release, ok := def.Releases[system]
		require.True(t, ok, system)
		assert.Len(t, release.SHA256, 64, system)
		assert.Equal(t, "bin/glab", release.Binary, system)
	}

	// A worker reaches a GitLab host with its own token: it is given no glab script (#44).
	assert.NotContains(t, Brief([]string{"git.example.com:default"}), "glab")
}
