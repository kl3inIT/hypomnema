//! Pairs the computer the app runs on as a node of the control plane it is signed in to, through the Client API as
//! the owner, as the Mac app does (`apps/shared/HypomnemaKit/Sources/HypomnemaKit/NodePairing.swift`, issue #2363;
//! the architect's answer 2 on #2266, after OpenClaw's administrator-minted enrollment,
//! `docs/gateway/pairing.md:81-103`): a new node taking only the work that names it (`CreateNode` with `named_only`),
//! or, when a node of the computer's name is there already, as after a reinstall, a new token for it
//! (`CreateNodeToken`), since node names are unique, made named-only again when it is not (`UpdateNode`). The token
//! goes to the Node's process and is never shown.

use crate::session::Session;
use serde::Deserialize;
use std::time::Duration;
use url::Url;

/// What the token made for a node that was there already is called, as `hypomnema nodes token list` shows it.
pub const TOKEN_NAME: &str = "windows-app";

pub struct Paired {
    pub token: String,
}

#[derive(Deserialize)]
struct Node {
    id: String,
    name: String,
    #[serde(default)]
    named_only: bool,
}

#[derive(Deserialize)]
struct Nodes {
    data: Vec<Node>,
}

#[derive(Deserialize)]
struct CreatedNode {
    token: Option<String>,
}

#[derive(Deserialize)]
struct CreatedToken {
    token: String,
}

fn client() -> Result<reqwest::Client, String> {
    reqwest::Client::builder()
        .timeout(Duration::from_secs(30))
        .redirect(reqwest::redirect::Policy::none())
        .build()
        .map_err(|error| error.to_string())
}

async fn answer<T: for<'de> Deserialize<'de>>(
    response: reqwest::Response,
    expected: reqwest::StatusCode,
) -> Result<T, String> {
    let status = response.status();
    if status == expected {
        return response
            .json::<T>()
            .await
            .map_err(|error| format!("The server's answer could not be read: {error}"));
    }
    let message = response
        .json::<serde_json::Value>()
        .await
        .ok()
        .and_then(|body| body.get("message")?.as_str().map(str::to_string));
    Err(match (status.as_u16(), message) {
        (401, _) => "The session has ended; sign in again.".to_string(),
        (403, _) => "Only the owner can pair a computer.".to_string(),
        (_, Some(message)) => message,
        (code, None) => format!("The server answered {code}."),
    })
}

pub async fn pair(session: &Session, name: &str) -> Result<Paired, String> {
    let origin = session.origin_url()?;
    let api = |path: &str| -> Result<Url, String> {
        origin
            .join(&format!("api/v1/{path}"))
            .map_err(|error| error.to_string())
    };
    let client = client()?;
    let cookie = session.cookie_header();
    let send = |request: reqwest::RequestBuilder| {
        request
            .header(reqwest::header::COOKIE, cookie.clone())
            .send()
    };
    let unreachable = |error: reqwest::Error| format!("Could not reach the server: {error}");

    let nodes: Nodes = answer(
        send(client.get(api("nodes")?)).await.map_err(unreachable)?,
        reqwest::StatusCode::OK,
    )
    .await?;
    if let Some(node) = nodes.data.iter().find(|node| node.name == name) {
        // A node that takes any work, as one paired before the setting or changed on the Machines page, is made
        // named-only again (`UpdateNode`), so the computer still takes only the work that names it (review of #2373).
        if !node.named_only {
            let _: serde_json::Value = answer(
                send(
                    client
                        .patch(api(&format!("nodes/{}", node.id))?)
                        .json(&serde_json::json!({ "named_only": true })),
                )
                .await
                .map_err(unreachable)?,
                reqwest::StatusCode::OK,
            )
            .await?;
        }
        let created: CreatedToken = answer(
            send(
                client
                    .post(api(&format!("nodes/{}/tokens", node.id))?)
                    .json(&serde_json::json!({ "name": TOKEN_NAME })),
            )
            .await
            .map_err(unreachable)?,
            reqwest::StatusCode::CREATED,
        )
        .await?;
        return Ok(Paired {
            token: created.token,
        });
    }
    let created: CreatedNode = answer(
        send(
            client
                .post(api("nodes")?)
                .json(&serde_json::json!({ "name": name, "named_only": true })),
        )
        .await
        .map_err(unreachable)?,
        reqwest::StatusCode::CREATED,
    )
    .await?;
    let token = created
        .token
        .ok_or_else(|| "The server sent no token.".to_string())?;
    Ok(Paired { token })
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::{BufRead, BufReader, Read, Write};
    use std::net::TcpListener;
    use std::sync::mpsc;
    use std::thread;

    /// A stand-in Client API on localhost: answers each request in turn and hands back what it was asked.
    fn serve(answers: Vec<(u16, &'static str)>) -> (String, mpsc::Receiver<String>) {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let origin = format!("http://{}", listener.local_addr().unwrap());
        let (sender, requests) = mpsc::channel();
        thread::spawn(move || {
            for (status, body) in answers {
                let (stream, _) = listener.accept().unwrap();
                let mut reader = BufReader::new(stream);
                let mut head = String::new();
                let mut length = 0;
                loop {
                    let mut line = String::new();
                    reader.read_line(&mut line).unwrap();
                    if let Some(value) = line.to_ascii_lowercase().strip_prefix("content-length:") {
                        length = value.trim().parse().unwrap();
                    }
                    if line == "\r\n" {
                        break;
                    }
                    head.push_str(&line);
                }
                let mut request_body = vec![0; length];
                reader.read_exact(&mut request_body).unwrap();
                sender
                    .send(format!(
                        "{head}\n{}",
                        String::from_utf8_lossy(&request_body)
                    ))
                    .unwrap();
                let mut stream = reader.into_inner();
                write!(
                    stream,
                    "HTTP/1.1 {status} X\r\ncontent-type: application/json\r\ncontent-length: {}\r\nconnection: close\r\n\r\n{body}",
                    body.len()
                )
                .unwrap();
            }
        });
        (origin, requests)
    }

    fn session(origin: &str) -> Session {
        Session {
            origin: origin.to_string(),
            cookie_name: "hypomnema_session".into(),
            cookie_value: "s".into(),
            expires: None,
        }
    }

    #[test]
    fn a_new_computer_is_added_named_only() {
        let (origin, requests) = serve(vec![
            (200, r#"{"data":[{"id":"node_1","name":"OTHER"}]}"#),
            (
                201,
                r#"{"node":{"id":"node_2","name":"DESK"},"token":"secret"}"#,
            ),
        ]);
        let paired = tauri::async_runtime::block_on(pair(&session(&origin), "DESK")).unwrap();
        assert_eq!(paired.token, "secret");
        let list = requests.recv().unwrap();
        assert!(list.starts_with("GET /api/v1/nodes "));
        assert!(list.contains("cookie: hypomnema_session=s"));
        let create = requests.recv().unwrap();
        assert!(create.starts_with("POST /api/v1/nodes "));
        let body: serde_json::Value =
            serde_json::from_str(create.split("\n\n").last().unwrap()).unwrap();
        assert_eq!(
            body,
            serde_json::json!({ "name": "DESK", "named_only": true })
        );
    }

    #[test]
    fn a_computer_paired_before_gets_a_new_token_for_its_node() {
        let (origin, requests) = serve(vec![
            (
                200,
                r#"{"data":[{"id":"node_2","name":"DESK","named_only":true}]}"#,
            ),
            (
                201,
                r#"{"id":"ntk_1","name":"windows-app","token":"again"}"#,
            ),
        ]);
        let paired = tauri::async_runtime::block_on(pair(&session(&origin), "DESK")).unwrap();
        assert_eq!(paired.token, "again");
        requests.recv().unwrap();
        let create = requests.recv().unwrap();
        assert!(create.starts_with("POST /api/v1/nodes/node_2/tokens "));
        assert!(create.ends_with(r#"{"name":"windows-app"}"#));
    }

    // Review of #2373: a node of the computer's name that takes any work, as one paired before the setting or turned
    // off on the Machines page, is made named-only again when the computer pairs with it.
    #[test]
    fn pairing_again_makes_the_node_named_only() {
        let (origin, requests) = serve(vec![
            (
                200,
                r#"{"data":[{"id":"node_2","name":"DESK","named_only":false}]}"#,
            ),
            (200, r#"{"id":"node_2","name":"DESK","named_only":true}"#),
            (
                201,
                r#"{"id":"ntk_1","name":"windows-app","token":"again"}"#,
            ),
        ]);
        let paired = tauri::async_runtime::block_on(pair(&session(&origin), "DESK")).unwrap();
        assert_eq!(paired.token, "again");
        requests.recv().unwrap();
        let change = requests.recv().unwrap();
        assert!(
            change.starts_with("PATCH /api/v1/nodes/node_2 "),
            "{change}"
        );
        assert!(change.ends_with(r#"{"named_only":true}"#), "{change}");
        assert!(requests
            .recv()
            .unwrap()
            .starts_with("POST /api/v1/nodes/node_2/tokens "));
    }

    #[test]
    fn a_refusal_says_the_servers_reason() {
        let (origin, _requests) = serve(vec![(
            403,
            r#"{"code":"forbidden","message":"owner only"}"#,
        )]);
        let error = tauri::async_runtime::block_on(pair(&session(&origin), "DESK"))
            .err()
            .unwrap();
        assert_eq!(error, "Only the owner can pair a computer.");
    }
}
