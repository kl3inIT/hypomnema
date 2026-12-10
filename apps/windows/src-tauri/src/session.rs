//! The web session: signing in through the Client API, and keeping the session in the Windows credential store.
//!
//! The session is the control plane's own HttpOnly cookie (`internal/controlplane/clientapi/session.go`), taken
//! from `POST /api/v1/session` (`api/openapi.yaml`, CreateSession) and kept with the system's credential store, as
//! OpenClaw keeps its saved Gateways' credentials (`apps/linux/src-tauri/src/gateway_profiles.rs`, keyring).

use serde::{Deserialize, Serialize};
use std::time::Duration;
use url::Url;

const KEYRING_SERVICE: &str = "dev.hypomnema.windows";
const COOKIE_NAMES: [&str; 2] = ["__Host-hypomnema_session", "hypomnema_session"];

/// A signed-in session, as kept in the credential store.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Session {
    /// The server's origin; the cookie is set for its host alone.
    pub origin: String,
    pub cookie_name: String,
    pub cookie_value: String,
    /// When the cookie ends, in seconds since the Unix epoch.
    pub expires: Option<i64>,
}

impl Session {
    pub fn origin_url(&self) -> Result<Url, String> {
        Url::parse(&self.origin).map_err(|error| error.to_string())
    }

    pub fn cookie_header(&self) -> String {
        format!("{}={}", self.cookie_name, self.cookie_value)
    }
}

/// What a saved session turned out to be on start.
pub enum Check {
    Valid,
    /// The server no longer knows it (signed out, expired).
    Ended,
    Unreachable(String),
}

fn client() -> Result<reqwest::Client, String> {
    reqwest::Client::builder()
        .timeout(Duration::from_secs(20))
        .redirect(reqwest::redirect::Policy::none())
        .build()
        .map_err(|error| error.to_string())
}

pub async fn sign_in(server: &Url, username: &str, password: &str) -> Result<Session, String> {
    let endpoint = server
        .join("api/v1/session")
        .map_err(|error| error.to_string())?;
    let response = client()?
        .post(endpoint)
        .json(&serde_json::json!({ "username": username, "password": password }))
        .send()
        .await
        .map_err(|error| unreachable_message(server, &error))?;
    let status = response.status();
    if status == reqwest::StatusCode::NO_CONTENT {
        let cookies: Vec<String> = response
            .headers()
            .get_all(reqwest::header::SET_COOKIE)
            .iter()
            .filter_map(|value| value.to_str().ok().map(str::to_string))
            .collect();
        return session_from_cookies(server, &cookies)
            .ok_or_else(|| "The server signed you in but sent no Hypomnema session.".to_string());
    }
    let retry = response
        .headers()
        .get(reqwest::header::RETRY_AFTER)
        .and_then(|value| value.to_str().ok())
        .map(str::to_string);
    let message = response
        .json::<serde_json::Value>()
        .await
        .ok()
        .and_then(|body| {
            body.get("message")
                .and_then(|m| m.as_str())
                .map(str::to_string)
        });
    Err(match status.as_u16() {
        401 => "Wrong name or password.".to_string(),
        429 => match retry {
            Some(seconds) => format!("Too many wrong tries. Try again in {seconds} seconds."),
            None => "Too many wrong tries. Try again later.".to_string(),
        },
        code => match message {
            Some(message) => format!("The server refused the sign-in ({code}): {message}"),
            None => format!("The server refused the sign-in ({code}). Is this a Hypomnema server?"),
        },
    })
}

/// What `GET /api/v1/me` says of a server, with the session cookie when there is one.
async fn me(
    origin: &Url,
    cookie: Option<String>,
) -> Result<(reqwest::StatusCode, Option<String>), String> {
    let endpoint = origin
        .join("api/v1/me")
        .map_err(|error| error.to_string())?;
    let mut request = client()?.get(endpoint);
    if let Some(cookie) = cookie {
        request = request.header(reqwest::header::COOKIE, cookie);
    }
    let response = request
        .send()
        .await
        .map_err(|error| unreachable_message(origin, &error))?;
    let status = response.status();
    let code = response
        .json::<serde_json::Value>()
        .await
        .ok()
        .and_then(|body| {
            body.get("code")
                .and_then(|c| c.as_str())
                .map(str::to_string)
        });
    Ok((status, code))
}

pub async fn check(session: &Session) -> Check {
    let Ok(origin) = session.origin_url() else {
        return Check::Ended;
    };
    match me(&origin, Some(session.cookie_header())).await {
        Ok((status, _)) if status.is_success() => Check::Valid,
        Ok((reqwest::StatusCode::UNAUTHORIZED, _)) => Check::Ended,
        Ok((status, _)) => Check::Unreachable(format!(
            "{} answered {status}.",
            origin.origin().ascii_serialization()
        )),
        Err(problem) => Check::Unreachable(problem),
    }
}

/// Ends the session on the server (`DELETE /api/v1/session`, DeleteSession), so its cookie in WebView2 is dead too.
pub async fn sign_out(session: &Session) -> Result<(), String> {
    let origin = session.origin_url()?;
    let endpoint = origin
        .join("api/v1/session")
        .map_err(|error| error.to_string())?;
    client()?
        .delete(endpoint)
        .header(reqwest::header::COOKIE, session.cookie_header())
        .send()
        .await
        .map_err(|error| unreachable_message(&origin, &error))?;
    Ok(())
}

/// Whether an address answers as a Hypomnema server before anyone signs in: its Client API refuses `/me`
/// without a session with its own error body (`api/openapi.yaml`, Error, code `unauthorized`).
pub async fn probe(server: &Url) -> Result<(), String> {
    match me(server, None).await? {
        (reqwest::StatusCode::UNAUTHORIZED, Some(code)) if code == "unauthorized" => Ok(()),
        (status, _) => Err(format!(
            "{} answered {status}, not as a Hypomnema server.",
            server.origin().ascii_serialization()
        )),
    }
}

fn unreachable_message(server: &Url, error: &reqwest::Error) -> String {
    let origin = server.origin().ascii_serialization();
    if error.is_timeout() {
        format!("{origin} did not answer in time.")
    } else if error.is_connect() {
        format!("Could not reach {origin}. Check the address and your network.")
    } else {
        format!("Could not reach {origin}: {error}")
    }
}

/// The session among a sign-in's Set-Cookie headers.
pub fn session_from_cookies(server: &Url, headers: &[String]) -> Option<Session> {
    headers.iter().find_map(|header| {
        let cookie = cookie::Cookie::parse(header.as_str()).ok()?;
        if !COOKIE_NAMES.contains(&cookie.name()) || cookie.value().is_empty() {
            return None;
        }
        Some(Session {
            origin: server.origin().ascii_serialization(),
            cookie_name: cookie.name().to_string(),
            cookie_value: cookie.value().to_string(),
            expires: cookie.expires_datetime().map(|at| at.unix_timestamp()),
        })
    })
}

/// The saved servers and which one the window shows: no secret, kept beside the sessions as OpenClaw keeps its
/// Gateway registry in the credential store (`gateway_profiles.rs`, `REGISTRY_ACCOUNT`).
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Registry {
    pub current: Option<String>,
    pub servers: Vec<Server>,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Server {
    pub origin: String,
    pub name: String,
}

impl Registry {
    /// Adds or renames a server and makes it the current one. A blank name keeps the old one, or the host.
    pub fn remember(&mut self, origin: &Url, name: &str) {
        let key = origin.origin().ascii_serialization();
        let name = name.trim();
        match self.servers.iter_mut().find(|server| server.origin == key) {
            Some(server) if !name.is_empty() => server.name = name.to_string(),
            Some(_) => {}
            None => self.servers.push(Server {
                origin: key.clone(),
                name: if name.is_empty() {
                    default_name(origin)
                } else {
                    name.to_string()
                },
            }),
        }
        self.current = Some(key);
    }

    pub fn remove(&mut self, origin: &str) {
        self.servers.retain(|server| server.origin != origin);
        if self.current.as_deref() == Some(origin) {
            self.current = None;
        }
    }

    pub fn current_server(&self) -> Option<&Server> {
        let current = self.current.as_deref()?;
        self.servers.iter().find(|server| server.origin == current)
    }
}

/// A server's name when none is given: its host, and its port when it has one.
pub fn default_name(origin: &Url) -> String {
    let host = origin.host_str().unwrap_or_default();
    match origin.port() {
        Some(port) => format!("{host}:{port}"),
        None => host.to_string(),
    }
}

const REGISTRY_ACCOUNT: &str = "servers";

fn entry(account: &str) -> Result<keyring::Entry, String> {
    keyring::Entry::new(KEYRING_SERVICE, account).map_err(credential_error)
}

fn read(account: &str) -> Result<Option<String>, String> {
    match entry(account)?.get_password() {
        Ok(saved) => Ok(Some(saved)),
        Err(keyring::Error::NoEntry) => Ok(None),
        Err(error) => Err(credential_error(error)),
    }
}

fn session_account(origin: &str) -> String {
    format!("session {origin}")
}

pub fn load_registry() -> Result<Registry, String> {
    Ok(read(REGISTRY_ACCOUNT)?
        .and_then(|saved| serde_json::from_str(&saved).ok())
        .unwrap_or_default())
}

pub fn save_registry(registry: &Registry) -> Result<(), String> {
    let saved = serde_json::to_string(registry).map_err(|error| error.to_string())?;
    entry(REGISTRY_ACCOUNT)?
        .set_password(&saved)
        .map_err(credential_error)
}

pub fn load(origin: &str) -> Result<Option<Session>, String> {
    Ok(read(&session_account(origin))?.and_then(|saved| serde_json::from_str(&saved).ok()))
}

pub fn save(session: &Session) -> Result<(), String> {
    let saved = serde_json::to_string(session).map_err(|error| error.to_string())?;
    entry(&session_account(&session.origin))?
        .set_password(&saved)
        .map_err(credential_error)
}

pub fn forget(origin: &str) -> Result<(), String> {
    match entry(&session_account(origin))?.delete_credential() {
        Ok(()) | Err(keyring::Error::NoEntry) => Ok(()),
        Err(error) => Err(credential_error(error)),
    }
}

// A store's error can carry the secret's bytes; say only what kind of failure it was, as OpenClaw does
// (`gateway_profiles.rs`, credential_error).
fn credential_error(error: keyring::Error) -> String {
    match error {
        keyring::Error::NoStorageAccess(_) | keyring::Error::NoDefaultStore => {
            "The Windows credential store is unavailable.".to_string()
        }
        _ => "Could not use the Windows credential store.".to_string(),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn takes_the_secure_session_cookie_for_the_servers_origin() {
        let server = Url::parse("https://zm.example.com/").unwrap();
        let session = session_from_cookies(
            &server,
            &[
                "other=1; Path=/".to_string(),
                "__Host-hypomnema_session=s3cr3t; Path=/; Expires=Wed, 06 Jan 2027 10:00:00 GMT; HttpOnly; Secure; SameSite=Lax"
                    .to_string(),
            ],
        )
        .unwrap();
        assert_eq!(session.origin, "https://zm.example.com");
        assert_eq!(session.cookie_name, "__Host-hypomnema_session");
        assert_eq!(session.cookie_value, "s3cr3t");
        assert_eq!(session.expires, Some(1_799_229_600));
        assert_eq!(session.cookie_header(), "__Host-hypomnema_session=s3cr3t");
    }

    #[test]
    fn takes_the_plain_cookie_of_a_loopback_server() {
        let server = Url::parse("http://127.0.0.1:8080/").unwrap();
        let session = session_from_cookies(
            &server,
            &["hypomnema_session=abc; Path=/; HttpOnly".to_string()],
        )
        .unwrap();
        assert_eq!(session.origin, "http://127.0.0.1:8080");
        assert_eq!(session.expires, None);
    }

    #[test]
    fn ignores_other_and_cleared_cookies() {
        let server = Url::parse("https://zm.example.com/").unwrap();
        assert!(session_from_cookies(&server, &["session=abc".to_string()]).is_none());
        assert!(
            session_from_cookies(&server, &["hypomnema_session=; Max-Age=0".to_string()]).is_none()
        );
    }

    #[test]
    fn the_registry_remembers_renames_and_removes_servers() {
        let mut registry = Registry::default();
        let zm = Url::parse("https://zm.example.com/").unwrap();
        let lab = Url::parse("https://localhost:8443/").unwrap();
        registry.remember(&zm, "");
        registry.remember(&lab, " Lab ");
        assert_eq!(registry.current.as_deref(), Some("https://localhost:8443"));
        assert_eq!(
            registry.servers,
            vec![
                Server {
                    origin: "https://zm.example.com".into(),
                    name: "zm.example.com".into()
                },
                Server {
                    origin: "https://localhost:8443".into(),
                    name: "Lab".into()
                },
            ]
        );
        registry.remember(&zm, "");
        assert_eq!(registry.current_server().unwrap().name, "zm.example.com");
        registry.remember(&zm, "Production");
        assert_eq!(registry.current_server().unwrap().name, "Production");
        registry.remove("https://zm.example.com");
        assert_eq!(registry.current, None);
        assert_eq!(registry.servers.len(), 1);
        registry.remove("https://nowhere.example.com");
        assert_eq!(registry.servers.len(), 1);
    }

    #[test]
    fn a_saved_session_round_trips() {
        let session = Session {
            origin: "https://zm.example.com".to_string(),
            cookie_name: "__Host-hypomnema_session".to_string(),
            cookie_value: "v".to_string(),
            expires: Some(1),
        };
        let saved = serde_json::to_string(&session).unwrap();
        assert_eq!(serde_json::from_str::<Session>(&saved).unwrap(), session);
    }
}
