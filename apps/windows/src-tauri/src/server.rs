//! The server address the owner types on the connection page.
//!
//! Adapted from OpenClaw `apps/linux/src-tauri/src/remote_gateway.rs` (`normalize_gateway_url`,
//! `is_private_host`, `is_private_address`; MIT, Copyright (c) 2026 OpenClaw Foundation): plaintext is limited
//! to loopback and private networks, and an address carries no credentials, query or fragment.

use std::net::IpAddr;
use url::Url;

/// The origin of the control plane, such as `https://hypomnema.example.com`: the only place the session
/// cookie is set for and the only origin the window keeps.
pub fn normalize(raw: &str) -> Result<Url, String> {
    let raw = raw.trim();
    let with_scheme = if raw.contains("://") {
        raw.to_string()
    } else {
        format!("https://{raw}")
    };
    let url = Url::parse(&with_scheme).map_err(|_| {
        "Enter the server's address, such as https://hypomnema.example.com.".to_string()
    })?;
    if !matches!(url.scheme(), "http" | "https") {
        return Err("The address must start with https:// or http://.".to_string());
    }
    let host = url
        .host_str()
        .filter(|host| !host.is_empty())
        .ok_or_else(|| "The address must name a host.".to_string())?;
    if !url.username().is_empty()
        || url.password().is_some()
        || url.query().is_some()
        || url.fragment().is_some()
    {
        return Err("The address must not hold a name, password, query or fragment.".to_string());
    }
    if url.path() != "/" {
        return Err(
            "Give the server's address without a path: the web client is at its root.".to_string(),
        );
    }
    if url.scheme() == "http" && !is_private_host(host) {
        return Err(
            "A public server needs https://. Plain http:// is only for this computer and private networks."
                .to_string(),
        );
    }
    Url::parse(&url.origin().ascii_serialization()).map_err(|error| error.to_string())
}

/// Whether two URLs share scheme, host and port.
pub fn same_origin(a: &Url, b: &Url) -> bool {
    a.origin() == b.origin()
}

/// Whether an address is on the server's host but at another scheme or port. A cookie is scoped to a host, not
/// to a port or a scheme (RFC 6265 §8.5), so the session cookie would reach such an address: the app loads none.
pub fn other_origin_of_host(url: &Url, server: &Url) -> bool {
    url.host_str().is_some() && url.host_str() == server.host_str() && !same_origin(url, server)
}

pub fn is_private_host(host: &str) -> bool {
    let host = host.trim_matches(['[', ']']).to_ascii_lowercase();
    if host == "localhost" || host.ends_with(".local") || host.ends_with(".ts.net") {
        return true;
    }
    host.parse::<IpAddr>()
        .is_ok_and(|address| is_private_address(&address))
}

fn is_private_address(address: &IpAddr) -> bool {
    match address {
        IpAddr::V4(address) => {
            let [first, second, _, _] = address.octets();
            address.is_loopback()
                || address.is_private()
                || address.is_link_local()
                || (first == 100 && (64..=127).contains(&second))
        }
        IpAddr::V6(address) => {
            let first = address.segments()[0];
            address.is_loopback() || first & 0xfe00 == 0xfc00 || first & 0xffc0 == 0xfe80
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn keeps_only_the_origin() {
        assert_eq!(
            normalize("https://hypomnema.example.com/")
                .unwrap()
                .as_str(),
            "https://hypomnema.example.com/"
        );
        assert_eq!(
            normalize(" hypomnema.example.com:8443 ").unwrap().as_str(),
            "https://hypomnema.example.com:8443/"
        );
        assert_eq!(
            normalize("http://127.0.0.1:8080").unwrap().as_str(),
            "http://127.0.0.1:8080/"
        );
    }

    #[test]
    fn refuses_credentials_queries_paths_and_other_schemes() {
        for raw in [
            "https://user:pw@hypomnema.example.com",
            "https://hypomnema.example.com/?token=x",
            "https://hypomnema.example.com/#x",
            "https://hypomnema.example.com/app",
            "ftp://hypomnema.example.com",
            "file:///C:/x",
            "",
        ] {
            assert!(normalize(raw).is_err(), "accepted {raw:?}");
        }
    }

    #[test]
    fn plain_http_only_for_private_hosts() {
        for host in [
            "127.0.0.1",
            "localhost",
            "10.0.0.7",
            "172.16.0.8",
            "192.168.0.9",
            "100.64.0.10",
            "studio.local",
            "zm.example.ts.net",
            "[::1]",
            "[fd00::1]",
        ] {
            assert!(
                normalize(&format!("http://{host}:8080")).is_ok(),
                "private host refused: {host}"
            );
        }
        for host in [
            "1.2.3.4",
            "100.128.0.1",
            "hypomnema.example.com",
            "[2001:db8::1]",
        ] {
            assert!(
                normalize(&format!("http://{host}:8080")).is_err(),
                "public plaintext accepted: {host}"
            );
            assert!(
                normalize(&format!("https://{host}:8080")).is_ok(),
                "public https refused: {host}"
            );
        }
    }

    #[test]
    fn origins_compare_scheme_host_and_port() {
        let server = normalize("https://hypomnema.example.com").unwrap();
        assert!(same_origin(
            &server,
            &Url::parse("https://hypomnema.example.com/runs?x=1").unwrap()
        ));
        assert!(!same_origin(
            &server,
            &Url::parse("http://hypomnema.example.com/").unwrap()
        ));
        assert!(!same_origin(
            &server,
            &Url::parse("https://hypomnema.example.com:8443/").unwrap()
        ));
        assert!(!same_origin(
            &server,
            &Url::parse("https://evil.hypomnema.example.com/").unwrap()
        ));
    }

    #[test]
    fn other_origins_of_the_servers_host() {
        let server = normalize("https://localhost:8443").unwrap();
        for raw in [
            "https://localhost:8444/probe",
            "http://localhost:8443/",
            "https://localhost/",
        ] {
            assert!(
                other_origin_of_host(&Url::parse(raw).unwrap(), &server),
                "{raw}"
            );
        }
        for raw in [
            "https://localhost:8443/api/v1/me",
            "https://127.0.0.1:8444/",
            "https://example.com/",
            "about:blank",
        ] {
            assert!(
                !other_origin_of_host(&Url::parse(raw).unwrap(), &server),
                "{raw}"
            );
        }
    }
}
