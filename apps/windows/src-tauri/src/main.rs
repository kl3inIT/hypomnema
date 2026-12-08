#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

//! Hypomnema for Windows: a window on the server's web client, a tray icon, and a connection page.
//!
//! The app bundles only its connection page; the product's UI is always the server's, reached as `web/` reaches
//! it, through the Client API and its session cookie. Laid out after OpenClaw's Tauri app
//! (`apps/linux/src-tauri`): a remote dashboard in the main webview, a tray with Open and Quit, and a window
//! that hides on close. The app carries the Node (`node.rs`), which keeps running while the window is closed.

#[cfg(target_os = "windows")]
mod job;
mod navigation;
mod node;
mod node_state;
mod pairing;
mod server;
mod session;
mod tray;
mod updates;
#[cfg(target_os = "windows")]
mod webview2;

use navigation::{Decision, NewWindow, Policy};
use serde::Serialize;
use std::collections::HashMap;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;
use tauri::webview::NewWindowResponse;
use tauri::{AppHandle, Manager, WebviewUrl, WebviewWindowBuilder};
use tauri_plugin_opener::OpenerExt;
use url::Url;

pub const MAIN: &str = "main";
const SIGN_IN_PREFIX: &str = "sign-in-";

#[derive(Default)]
struct AppState {
    /// Each window's navigation policy, by its label.
    policies: Mutex<HashMap<String, Policy>>,
    sign_in_windows: AtomicU64,
}

impl AppState {
    fn server(&self) -> Option<Url> {
        self.policies
            .lock()
            .expect("policies")
            .get(MAIN)
            .and_then(|policy| policy.server.clone())
    }
}

fn open_external(app: &AppHandle, url: &Url) {
    if app.opener().open_url(url.as_str(), None::<&str>).is_err() {
        eprintln!("Could not open a link in the default browser.");
    }
}

fn navigation_allowed(app: &AppHandle, label: &str, url: &Url) -> bool {
    let decision = app
        .state::<AppState>()
        .policies
        .lock()
        .expect("policies")
        .entry(label.to_string())
        .or_default()
        .navigation(url);
    match decision {
        Decision::Allow => true,
        Decision::OpenExternal => {
            open_external(app, url);
            false
        }
        Decision::Deny => false,
    }
}

/// The server a window shows, as its navigation policy holds it.
fn server_of(app: &AppHandle, label: &str) -> Option<Url> {
    app.state::<AppState>()
        .policies
        .lock()
        .expect("policies")
        .get(label)
        .and_then(|policy| policy.server.clone())
}

/// Keeps the window's requests, and so the session cookie, to the server's exact origin.
fn guard(app: &AppHandle, window: &tauri::WebviewWindow) -> Result<(), String> {
    #[cfg(target_os = "windows")]
    {
        let app = app.clone();
        let label = window.label().to_string();
        webview2::keep_to_origin(window, move || server_of(&app, &label))
    }
    #[cfg(not(target_os = "windows"))]
    {
        let _ = (app, window);
        Ok(())
    }
}

fn new_window_requested(app: &AppHandle, url: Url) -> NewWindowResponse<tauri::Wry> {
    let server = app.state::<AppState>().server();
    match navigation::new_window(server.as_ref(), &url) {
        NewWindow::SignIn => {
            if let Some(server) = server {
                if let Err(error) = open_sign_in_window(app, server, url) {
                    eprintln!("Could not open the sign-in window: {error}");
                }
            }
        }
        NewWindow::OpenExternal => open_external(app, &url),
        NewWindow::Deny => {}
    }
    NewWindowResponse::Deny
}

fn window_builder<'a>(
    app: &'a AppHandle,
    label: &str,
    url: WebviewUrl,
) -> WebviewWindowBuilder<'a, tauri::Wry, AppHandle> {
    let navigation_app = app.clone();
    let navigation_label = label.to_string();
    let new_window_app = app.clone();
    WebviewWindowBuilder::new(app, label, url)
        .on_navigation(move |url| navigation_allowed(&navigation_app, &navigation_label, url))
        .on_new_window(move |url, _| new_window_requested(&new_window_app, url))
}

/// A window of its own for a sign-in that comes back to the server, as a browser opens target=_blank: the
/// main window's page keeps waiting for it, and the window shares the session cookie. It opens blank and goes
/// to the address only once its requests are guarded.
fn open_sign_in_window(app: &AppHandle, server: Url, url: Url) -> Result<(), String> {
    let state = app.state::<AppState>();
    let label = format!(
        "{SIGN_IN_PREFIX}{}",
        state.sign_in_windows.fetch_add(1, Ordering::Relaxed)
    );
    state
        .policies
        .lock()
        .expect("policies")
        .insert(label.clone(), Policy::returning_to(server));
    let blank = Url::parse("about:blank").map_err(|error| error.to_string())?;
    let window = window_builder(app, &label, WebviewUrl::External(blank))
        .title("Sign in")
        .inner_size(720.0, 800.0)
        .build()
        .map_err(|error| error.to_string())?;
    let opened =
        guard(app, &window).and_then(|()| window.navigate(url).map_err(|error| error.to_string()));
    if opened.is_err() {
        let _ = window.destroy();
    }
    opened
}

fn open_main(app: &AppHandle, session: &session::Session) -> Result<(), String> {
    let origin = session.origin_url()?;
    app.state::<AppState>()
        .policies
        .lock()
        .expect("policies")
        .insert(MAIN.to_string(), Policy::showing(origin));
    let window = app
        .get_webview_window(MAIN)
        .ok_or("The main window is gone.")?;
    #[cfg(target_os = "windows")]
    {
        webview2::open_signed_in(&window, session)
    }
    #[cfg(not(target_os = "windows"))]
    {
        let _ = window;
        Err("Only the Windows build sets the session cookie.".to_string())
    }
}

/// The current server's state, as the Connection tab shows it with an icon.
#[derive(Serialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
enum Status {
    /// No server is saved yet.
    NotConfigured,
    Connected,
    /// The server answers, and this app holds no session for it.
    SignedOut,
    /// The saved session is one the server no longer knows.
    Expired,
    Unreachable {
        detail: String,
    },
}

async fn status_of(origin: &str) -> Result<Status, String> {
    let Some(saved) = session::load(origin)? else {
        return Ok(Status::SignedOut);
    };
    Ok(match session::check(&saved).await {
        session::Check::Valid => Status::Connected,
        session::Check::Ended => Status::Expired,
        session::Check::Unreachable(detail) => Status::Unreachable { detail },
    })
}

#[derive(Serialize)]
struct ServerView {
    origin: String,
    name: String,
    current: bool,
    signed_in: bool,
}

#[derive(Serialize)]
struct Overview {
    version: String,
    current: Option<ServerView>,
    servers: Vec<ServerView>,
    status: Status,
    /// The window is on its way to the server.
    opened: bool,
    update: updates::UpdateStatus,
}

async fn overview(app: &AppHandle, open: bool) -> Result<Overview, String> {
    let registry = session::load_registry()?;
    let mut servers = Vec::new();
    for server in &registry.servers {
        servers.push(ServerView {
            origin: server.origin.clone(),
            name: server.name.clone(),
            current: registry.current.as_deref() == Some(server.origin.as_str()),
            signed_in: session::load(&server.origin)?.is_some(),
        });
    }
    let (status, opened) = match registry.current_server() {
        None => (Status::NotConfigured, false),
        Some(server) => {
            let status = status_of(&server.origin).await?;
            let opened = open
                && matches!(status, Status::Connected)
                && match session::load(&server.origin)? {
                    Some(saved) => open_main(app, &saved).is_ok(),
                    None => false,
                };
            (status, opened)
        }
    };
    let current = servers
        .iter()
        .find(|server| server.current)
        .map(|server| ServerView {
            origin: server.origin.clone(),
            name: server.name.clone(),
            current: true,
            signed_in: server.signed_in,
        });
    Ok(Overview {
        version: app.package_info().version.to_string(),
        current,
        servers,
        status,
        opened,
        update: app.state::<updates::UpdateState>().status(),
    })
}

/// The Connection window's state, without leaving it.
#[tauri::command]
async fn connection(app: AppHandle) -> Result<Overview, String> {
    overview(&app, false).await
}

/// On start: opens the current server when its saved session still works.
#[tauri::command]
async fn resume(app: AppHandle) -> Result<Overview, String> {
    overview(&app, true).await
}

/// Test: whether the address answers as a Hypomnema server, and whether the saved session still works.
#[tauri::command]
async fn test(server: String) -> Result<Status, String> {
    let server = server::normalize(&server)?;
    let origin = server.origin().ascii_serialization();
    if session::load(&origin)?.is_some() {
        return status_of(&origin).await;
    }
    Ok(match session::probe(&server).await {
        Ok(()) => Status::SignedOut,
        Err(detail) => Status::Unreachable { detail },
    })
}

#[tauri::command]
async fn sign_in(
    app: AppHandle,
    server: String,
    name: String,
    username: String,
    password: String,
) -> Result<(), String> {
    let server = server::normalize(&server)?;
    let session = session::sign_in(&server, &username, &password).await?;
    session::save(&session)?;
    let mut registry = session::load_registry()?;
    registry.remember(&server, &name);
    session::save_registry(&registry)?;
    open_main(&app, &session)
}

/// Makes a saved server the current one and opens it when its session still works.
#[tauri::command]
async fn open_server(app: AppHandle, origin: String) -> Result<Overview, String> {
    let mut registry = session::load_registry()?;
    let server = registry
        .servers
        .iter()
        .find(|server| server.origin == origin)
        .ok_or("That server is not saved.")?;
    registry.current = Some(server.origin.clone());
    session::save_registry(&registry)?;
    overview(&app, true).await
}

/// Signs this app out of a server: the server ends the session, and the saved one is forgotten even when the
/// server cannot be reached.
#[tauri::command]
async fn sign_out(app: AppHandle, origin: String) -> Result<Overview, String> {
    if let Some(saved) = session::load(&origin)? {
        let _ = session::sign_out(&saved).await;
    }
    session::forget(&origin)?;
    overview(&app, false).await
}

/// Removes a saved server and signs this app out of it.
#[tauri::command]
async fn remove_server(app: AppHandle, origin: String) -> Result<Overview, String> {
    if let Some(saved) = session::load(&origin)? {
        let _ = session::sign_out(&saved).await;
    }
    session::forget(&origin)?;
    let mut registry = session::load_registry()?;
    registry.remove(&origin);
    session::save_registry(&registry)?;
    overview(&app, false).await
}

/// Checks the fixed-tag `windows-stable` feed now for a newer Windows release.
#[tauri::command]
async fn check_for_updates(app: AppHandle) -> Result<updates::UpdateStatus, String> {
    updates::check(&app, true)
        .await
        .ok_or_else(|| "An update check is already running.".to_string())
}

/// Downloads the available update, emitting progress events until it is ready to install.
#[tauri::command]
async fn download_update(app: AppHandle) -> Result<updates::UpdateStatus, String> {
    updates::download(&app).await
}

/// Quits the app, installs the downloaded update, and reopens on the new version.
#[tauri::command]
fn install_update(app: AppHandle) -> Result<(), String> {
    updates::install(&app)
}

fn show_main(app: &AppHandle) {
    if let Some(window) = app.get_webview_window(MAIN) {
        let _ = window.show();
        let _ = window.unminimize();
        let _ = window.set_focus();
    }
}

/// The tray's Connection…: the main window shows the bundled Connection window again.
fn show_connection(app: &AppHandle) {
    show_bundled_tab(app, "connection");
}

/// Opens the bundled Connection window directly on the About tab (for the tray's update notice).
fn show_about(app: &AppHandle) {
    show_bundled_tab(app, "about");
}

fn show_bundled_tab(app: &AppHandle, hash: &str) {
    show_main(app);
    if let Some(window) = app.get_webview_window(MAIN) {
        let base = if cfg!(target_os = "windows") {
            "http://tauri.localhost/index.html"
        } else {
            "tauri://localhost/index.html"
        };
        if let Ok(url) = Url::parse(&format!("{base}#{hash}")) {
            let _ = window.navigate(url);
        }
    }
}

/// Pairs this computer as a node of the current server, signed in as the owner: no token is shown or copied (the
/// architect's answer 2 on #2266). Without a session, the Connection window opens to sign in first.
async fn pair_this_computer(app: AppHandle) {
    let supervisor = app.state::<Arc<node::Supervisor>>().inner().clone();
    if !supervisor.begin_pairing() {
        return;
    }
    let saved = session::load_registry().and_then(|registry| match registry.current_server() {
        Some(server) => session::load(&server.origin),
        None => Ok(None),
    });
    let result = match saved {
        Ok(Some(saved)) => {
            let name = node_state::node_name(std::env::var("COMPUTERNAME").ok().as_deref());
            match pairing::pair(&saved, &name).await {
                Ok(paired) => {
                    let paired_with = supervisor.clone();
                    tauri::async_runtime::spawn_blocking(move || {
                        paired_with.pair(&saved.origin, &paired.token)
                    })
                    .await
                    .unwrap_or_else(|error| Err(error.to_string()))
                }
                Err(error) => Err(error),
            }
        }
        Ok(None) => {
            show_connection(&app);
            Err("Sign in as the owner to the server this computer will work for.".to_string())
        }
        Err(error) => Err(error),
    };
    supervisor.end_pairing(result.err());
}

/// The web client's Machines page, where the node this computer was paired as is listed.
fn open_machines(app: &AppHandle) {
    let Some(page) = app
        .state::<AppState>()
        .server()
        .and_then(|server| server.join("settings/machines").ok())
    else {
        show_connection(app);
        return;
    };
    show_main(app);
    if let Some(window) = app.get_webview_window(MAIN) {
        let _ = window.navigate(page);
    }
}

/// The tray's Node actions; each that waits on the Node runs off the main thread.
fn node_action(app: &AppHandle, id: &str) {
    let supervisor = app.state::<Arc<node::Supervisor>>().inner().clone();
    match id {
        node_state::PAIR_ID => {
            tauri::async_runtime::spawn(pair_this_computer(app.clone()));
        }
        node_state::STOP_ID => {
            std::thread::spawn(move || supervisor.stop());
        }
        node_state::START_ID => {
            std::thread::spawn(move || supervisor.start());
        }
        node_state::MACHINES_ID => open_machines(app),
        _ => {}
    }
}

/// Quit: the Node and what it started end before the app does, as OpenClaw's desktop node ends with its app
/// (`desktop_node_process.rs`, `stop`).
fn quit(app: &AppHandle) {
    let app = app.clone();
    std::thread::spawn(move || {
        app.state::<Arc<node::Supervisor>>().shutdown();
        app.exit(0);
    });
}

/// Follows the Node and shows its rows in the tray when they change.
fn follow_node(app: AppHandle, supervisor: Arc<node::Supervisor>) {
    std::thread::spawn(move || {
        let mut shown = Vec::new();
        loop {
            let rows = supervisor.tick();
            if rows != shown {
                tray::update(&app, rows.clone());
                shown = rows;
            }
            std::thread::sleep(Duration::from_millis(500));
        }
    });
}

fn main() {
    tauri::Builder::default()
        // A second launch shows the running app's window instead of a second tray icon.
        .plugin(tauri_plugin_single_instance::init(|app, _, _| {
            show_main(app)
        }))
        .plugin(tauri_plugin_opener::init())
        .plugin(tauri_plugin_updater::Builder::new().build())
        .manage(AppState::default())
        .manage(updates::UpdateState::default())
        .invoke_handler(tauri::generate_handler![
            connection,
            resume,
            test,
            sign_in,
            open_server,
            sign_out,
            remove_server,
            check_for_updates,
            download_update,
            install_update
        ])
        .setup(|app| {
            let window = window_builder(app.handle(), MAIN, WebviewUrl::App("index.html".into()))
                .title("Hypomnema")
                .inner_size(1200.0, 800.0)
                .min_inner_size(720.0, 520.0)
                .center()
                .build()?;
            guard(app.handle(), &window)?;
            let home = node::home().ok_or("LOCALAPPDATA is not set.")?;
            let supervisor = Arc::new(node::Supervisor::new(node::executable()?, home));
            supervisor.start_if_wanted();
            let tray_handles = tray::build(app, &supervisor.tick())?;
            app.manage(tray_handles);
            app.manage(supervisor.clone());
            follow_node(app.handle().clone(), supervisor);
            updates::start_background_loop(app.handle().clone());
            Ok(())
        })
        .on_window_event(|window, event| match event {
            // Closing the window keeps the app in the tray, and the Node running (OpenClaw main.rs, CloseRequested).
            tauri::WindowEvent::CloseRequested { api, .. } if window.label() == MAIN => {
                api.prevent_close();
                let _ = window.hide();
            }
            tauri::WindowEvent::Destroyed if window.label().starts_with(SIGN_IN_PREFIX) => {
                window
                    .app_handle()
                    .state::<AppState>()
                    .policies
                    .lock()
                    .expect("policies")
                    .remove(window.label());
            }
            _ => {}
        })
        .run(tauri::generate_context!())
        .expect("Hypomnema failed to start");
}
