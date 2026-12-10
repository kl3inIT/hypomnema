//! Where a navigation in the app's windows may go.
//!
//! From OpenClaw: other origins open in the default browser (`apps/linux/src-tauri/src/main.rs:143-149`,
//! `main.rs:3159-3162`), and an identity provider's redirects, links and forms
//! stay in the window once a sign-in has left the dashboard, "so its cookies authenticate the returning page"
//! (`apps/macos/Sources/OpenClaw/ControlUIDocumentHost+NavigationPolicy.swift:119-130`).
//! Which flows return to Hypomnema is Hypomnema's own: the GitHub App's registration and installation pages
//! (`internal/controlplane/githubapp/githubapp.go:86`, `app.go:145`) and a remote MCP server's OAuth sign-in,
//! whose `redirect_uri` is the control plane's callback (`internal/controlplane/integration/mcpoauth.go:54`).

use crate::server::{other_origin_of_host, same_origin};
use url::Url;

const MCP_CALLBACK_PATH: &str = "/api/v1/integrations/mcp/oauth/callback";

#[derive(Debug, PartialEq, Eq)]
pub enum Decision {
    /// Load it in this window.
    Allow,
    /// Leave this window where it is and open the address in the default browser.
    OpenExternal,
    /// Load nothing.
    Deny,
}

/// The policy of one window: the server it shows, and whether a sign-in that returns to it is under way.
#[derive(Debug, Default)]
pub struct Policy {
    pub server: Option<Url>,
    returning: bool,
}

impl Policy {
    /// The main window, signed in to server.
    pub fn showing(server: Url) -> Self {
        Self {
            server: Some(server),
            returning: false,
        }
    }

    /// A window opened for a sign-in that comes back to the server.
    pub fn returning_to(server: Url) -> Self {
        Self {
            server: Some(server),
            returning: true,
        }
    }

    pub fn navigation(&mut self, url: &Url) -> Decision {
        if is_app_page(url) || url.as_str() == "about:blank" {
            return Decision::Allow;
        }
        if !is_web_url(url) {
            return if matches!(url.scheme(), "mailto" | "tel") {
                Decision::OpenExternal
            } else {
                Decision::Deny
            };
        }
        let Some(server) = &self.server else {
            return Decision::OpenExternal;
        };
        if same_origin(url, server) {
            self.returning = false;
            return Decision::Allow;
        }
        // Another port or scheme of the server's host would get the session cookie, even mid-sign-in.
        if other_origin_of_host(url, server) {
            return Decision::OpenExternal;
        }
        if self.returning || returns_to(url, server) {
            self.returning = true;
            return Decision::Allow;
        }
        Decision::OpenExternal
    }
}

/// What a request for a new window (a link with target=_blank, window.open) becomes.
#[derive(Debug, PartialEq, Eq)]
pub enum NewWindow {
    /// An in-app window, sharing the session, for a sign-in that returns to the server.
    SignIn,
    OpenExternal,
    Deny,
}

pub fn new_window(server: Option<&Url>, url: &Url) -> NewWindow {
    if is_web_url(url) {
        if server.is_some_and(|server| returns_to(url, server)) {
            NewWindow::SignIn
        } else {
            NewWindow::OpenExternal
        }
    } else if matches!(url.scheme(), "mailto" | "tel") {
        NewWindow::OpenExternal
    } else {
        NewWindow::Deny
    }
}

/// The bundled connection page, which Tauri serves at http://tauri.localhost on Windows.
pub fn is_app_page(url: &Url) -> bool {
    url.scheme() == "tauri"
        || (matches!(url.scheme(), "http" | "https") && url.host_str() == Some("tauri.localhost"))
}

fn is_web_url(url: &Url) -> bool {
    matches!(url.scheme(), "http" | "https")
        && url.has_host()
        && url.username().is_empty()
        && url.password().is_none()
}

/// Whether the address starts a flow that ends back on the server, carrying its session cookie.
fn returns_to(url: &Url, server: &Url) -> bool {
    if url.scheme() != "https" || other_origin_of_host(url, server) {
        return false;
    }
    if url.host_str() == Some("github.com") {
        let segments: Vec<&str> = url
            .path()
            .trim_end_matches('/')
            .split('/')
            .skip(1)
            .collect();
        return matches!(
            segments.as_slice(),
            ["settings", "apps", "new"]
                | ["organizations", _, "settings", "apps", "new"]
                | ["apps", _, "installations", "new"]
        );
    }
    url.query_pairs()
        .filter(|(key, _)| key == "redirect_uri")
        .filter_map(|(_, value)| Url::parse(&value).ok())
        .any(|redirect| {
            same_origin(&redirect, server)
                && (redirect.path() == MCP_CALLBACK_PATH
                    || redirect
                        .path()
                        .starts_with(&format!("{MCP_CALLBACK_PATH}/")))
        })
}

#[cfg(test)]
mod tests {
    use super::*;

    fn url(raw: &str) -> Url {
        Url::parse(raw).unwrap()
    }

    fn signed_in() -> Policy {
        Policy {
            server: Some(url("https://zm.example.com/")),
            returning: false,
        }
    }

    #[test]
    fn the_server_and_the_connection_page_stay_in_the_window() {
        let mut policy = signed_in();
        assert_eq!(
            policy.navigation(&url("https://zm.example.com/runs/1")),
            Decision::Allow
        );
        assert_eq!(
            policy.navigation(&url("http://tauri.localhost/index.html")),
            Decision::Allow
        );
        assert_eq!(policy.navigation(&url("about:blank")), Decision::Allow);
    }

    #[test]
    fn other_origins_open_in_the_browser() {
        let mut policy = signed_in();
        for raw in [
            "https://docs.example.com/",
            "http://zm.example.com/",
            "https://zm.example.com:8443/",
            "https://evil.zm.example.com/",
            "https://github.com/kl3inIT/hypomnema/pull/1",
            "mailto:owner@example.com",
        ] {
            assert_eq!(
                policy.navigation(&url(raw)),
                Decision::OpenExternal,
                "{raw}"
            );
        }
        assert_eq!(
            policy.navigation(&url("file:///C:/Windows/win.ini")),
            Decision::Deny
        );
        assert_eq!(
            policy.navigation(&url("javascript:alert(1)")),
            Decision::Deny
        );
        assert_eq!(
            policy.navigation(&url("https://user:pw@zm.example.com/")),
            Decision::Deny
        );
    }

    #[test]
    fn without_a_server_every_web_address_opens_in_the_browser() {
        let mut policy = Policy::default();
        assert_eq!(
            policy.navigation(&url("https://zm.example.com/")),
            Decision::OpenExternal
        );
        assert_eq!(
            policy.navigation(&url("http://tauri.localhost/")),
            Decision::Allow
        );
    }

    #[test]
    fn a_github_app_install_stays_in_the_window_until_it_returns() {
        let mut policy = signed_in();
        for raw in [
            "https://github.com/apps/hypomnema-zm/installations/new",
            "https://github.com/login?return_to=%2Fapps%2Fhypomnema-zm",
            "https://github.com/sessions/two-factor",
            "https://github.com/apps/hypomnema-zm/installations/select_target",
        ] {
            assert_eq!(policy.navigation(&url(raw)), Decision::Allow, "{raw}");
        }
        assert_eq!(
            policy.navigation(&url(
                "https://zm.example.com/api/v1/integrations/github/app/installed?installation_id=1"
            )),
            Decision::Allow
        );
        // Back on the server, the flow is over.
        assert_eq!(
            policy.navigation(&url("https://github.com/sessions/two-factor")),
            Decision::OpenExternal
        );
    }

    #[test]
    fn github_app_registration_starts_a_returning_flow() {
        for raw in [
            "https://github.com/settings/apps/new?state=abc",
            "https://github.com/organizations/acme/settings/apps/new?state=abc",
        ] {
            assert_eq!(signed_in().navigation(&url(raw)), Decision::Allow, "{raw}");
        }
        assert_eq!(
            signed_in().navigation(&url("http://github.com/settings/apps/new")),
            Decision::OpenExternal
        );
    }

    #[test]
    fn an_mcp_sign_in_returns_only_to_this_servers_callback() {
        let server = url("https://zm.example.com/");
        let mine = url(
            "https://auth.example.org/authorize?client_id=x&redirect_uri=https%3A%2F%2Fzm.example.com%2Fapi%2Fv1%2Fintegrations%2Fmcp%2Foauth%2Fcallback%2Fab12",
        );
        assert_eq!(new_window(Some(&server), &mine), NewWindow::SignIn);
        let elsewhere = url(
            "https://auth.example.org/authorize?redirect_uri=https%3A%2F%2Fevil.example.com%2Fapi%2Fv1%2Fintegrations%2Fmcp%2Foauth%2Fcallback",
        );
        assert_eq!(
            new_window(Some(&server), &elsewhere),
            NewWindow::OpenExternal
        );
        let other_path = url(
            "https://auth.example.org/authorize?redirect_uri=https%3A%2F%2Fzm.example.com%2Fapi%2Fv1%2Fintegrations%2Fmcp%2Foauth%2Fcallbackx",
        );
        assert_eq!(
            new_window(Some(&server), &other_path),
            NewWindow::OpenExternal
        );
        assert_eq!(new_window(None, &mine), NewWindow::OpenExternal);
        assert_eq!(
            new_window(Some(&server), &url("https://example.com/doc")),
            NewWindow::OpenExternal
        );
        assert_eq!(
            new_window(Some(&server), &url("file:///C:/x")),
            NewWindow::Deny
        );
        // An identity provider on another port of the server's host would get its session cookie.
        let same_host = url(
            "https://zm.example.com:8444/authorize?redirect_uri=https%3A%2F%2Fzm.example.com%2Fapi%2Fv1%2Fintegrations%2Fmcp%2Foauth%2Fcallback",
        );
        assert_eq!(
            new_window(Some(&server), &same_host),
            NewWindow::OpenExternal
        );
    }

    #[test]
    fn a_sign_in_window_follows_the_identity_provider_back_to_the_server() {
        let mut policy = Policy::returning_to(url("https://zm.example.com/"));
        assert_eq!(
            policy.navigation(&url("https://accounts.example.org/login")),
            Decision::Allow
        );
        assert_eq!(
            policy.navigation(&url(
                "https://zm.example.com/api/v1/integrations/mcp/oauth/callback?code=x"
            )),
            Decision::Allow
        );
        assert_eq!(
            policy.navigation(&url("https://accounts.example.org/login")),
            Decision::OpenExternal
        );
    }

    #[test]
    fn a_sign_in_never_loads_another_port_of_the_servers_host() {
        let mut policy = Policy::returning_to(url("https://zm.example.com/"));
        assert_eq!(
            policy.navigation(&url("https://accounts.example.org/login")),
            Decision::Allow
        );
        for raw in [
            "https://zm.example.com:8444/login",
            "http://zm.example.com/login",
        ] {
            assert_eq!(
                policy.navigation(&url(raw)),
                Decision::OpenExternal,
                "{raw}"
            );
        }
    }
}
