//! Setting the session cookie in WebView2 and opening the server.
//!
//! The session cookie is HttpOnly, so no page script can set it (OpenClaw's Tauri app injects its auth through
//! an initialization script, `apps/linux/src-tauri/src/main.rs:83-119`, which this cookie rules out); WebView2's
//! cookie manager (`ICoreWebView2_2::CookieManager`) sets it natively. A domain without a leading dot makes it
//! a host-only cookie: it is sent to the server's host and to no other.
//!
//! A cookie has no port or scheme of its own (RFC 6265 §8.5): Chromium sends a host-only cookie to every port of
//! its host. So each window refuses, before it leaves, any request to the server's host at another port or
//! scheme (`keep_to_origin`), and the cookie reaches the server's exact origin alone. The hook is WebView2's
//! WebResourceRequested, with the filter wry adds for Tauri's own protocol (`wry/src/webview2/mod.rs`,
//! `AddWebResourceRequestedFilterWithRequestSourceKinds`, for workers and frames too).

use crate::server::other_origin_of_host;
use crate::session::Session;
use tauri::WebviewWindow;
use url::Url;
use webview2_com::Microsoft::Web::WebView2::Win32::{
    ICoreWebView2_2, ICoreWebView2_22, COREWEBVIEW2_COOKIE_SAME_SITE_KIND_LAX,
    COREWEBVIEW2_WEB_RESOURCE_CONTEXT_ALL, COREWEBVIEW2_WEB_RESOURCE_REQUEST_SOURCE_KINDS_ALL,
};
use webview2_com::{take_pwstr, WebResourceRequestedEventHandler};
use windows_core::{Interface, HSTRING, PCWSTR, PWSTR};

/// Refuses every request of this window to another port or scheme of the server's host, server being the one
/// the window shows when the request is made.
pub fn keep_to_origin(
    webview: &WebviewWindow,
    server: impl Fn() -> Option<Url> + Send + 'static,
) -> Result<(), String> {
    let (done, result) = std::sync::mpsc::channel();
    webview
        .with_webview(move |platform| {
            let outcome = (|| -> windows_core::Result<()> {
                // SAFETY: WebView2's COM objects are used on the webview's own thread, where with_webview runs
                // and where WebView2 raises its events.
                unsafe {
                    let environment = platform.environment();
                    let core = platform.controller().CoreWebView2()?;
                    let filter = HSTRING::from("*");
                    match core.cast::<ICoreWebView2_22>() {
                        Ok(core) => core.AddWebResourceRequestedFilterWithRequestSourceKinds(
                            &filter,
                            COREWEBVIEW2_WEB_RESOURCE_CONTEXT_ALL,
                            COREWEBVIEW2_WEB_RESOURCE_REQUEST_SOURCE_KINDS_ALL,
                        )?,
                        Err(_) => core.AddWebResourceRequestedFilter(
                            &filter,
                            COREWEBVIEW2_WEB_RESOURCE_CONTEXT_ALL,
                        )?,
                    }
                    let mut token = 0;
                    core.add_WebResourceRequested(
                        &WebResourceRequestedEventHandler::create(Box::new(move |_, args| {
                            let Some(args) = args else {
                                return Ok(());
                            };
                            let mut uri = PWSTR::null();
                            args.Request()?.Uri(&mut uri)?;
                            let Ok(url) = Url::parse(&take_pwstr(uri)) else {
                                return Ok(());
                            };
                            if server().is_some_and(|server| other_origin_of_host(&url, &server)) {
                                let refused = environment.CreateWebResourceResponse(
                                    None,
                                    403,
                                    &HSTRING::from("Forbidden"),
                                    &HSTRING::new(),
                                )?;
                                args.SetResponse(&refused)?;
                            }
                            Ok(())
                        })),
                        &mut token,
                    )?;
                }
                Ok(())
            })();
            let _ = done.send(outcome.map_err(|error| error.message().to_string()));
        })
        .map_err(|error| error.to_string())?;
    result
        .recv()
        .map_err(|_| "The window closed before its requests were guarded.".to_string())?
}

pub fn open_signed_in(webview: &WebviewWindow, session: &Session) -> Result<(), String> {
    let origin = session.origin_url()?;
    let host = origin
        .host_str()
        .ok_or("The server has no host.")?
        .to_string();
    let secure = origin.scheme() == "https";
    let session = session.clone();
    let (done, result) = std::sync::mpsc::channel();
    webview
        .with_webview(move |platform| {
            let outcome = (|| -> windows_core::Result<()> {
                // SAFETY: WebView2's COM objects are used on the webview's own thread, where with_webview runs.
                unsafe {
                    let core = platform.controller().CoreWebView2()?;
                    let manager = core.cast::<ICoreWebView2_2>()?.CookieManager()?;
                    let name = HSTRING::from(session.cookie_name.as_str());
                    let value = HSTRING::from(session.cookie_value.as_str());
                    let domain = HSTRING::from(host.as_str());
                    let path = HSTRING::from("/");
                    let cookie = manager.CreateCookie(
                        PCWSTR(name.as_ptr()),
                        PCWSTR(value.as_ptr()),
                        PCWSTR(domain.as_ptr()),
                        PCWSTR(path.as_ptr()),
                    )?;
                    cookie.SetIsHttpOnly(true)?;
                    cookie.SetIsSecure(secure)?;
                    cookie.SetSameSite(COREWEBVIEW2_COOKIE_SAME_SITE_KIND_LAX)?;
                    if let Some(expires) = session.expires {
                        cookie.SetExpires(expires as f64)?;
                    }
                    manager.AddOrUpdateCookie(&cookie)?;
                    let target = HSTRING::from(origin.as_str());
                    core.Navigate(PCWSTR(target.as_ptr()))?;
                }
                Ok(())
            })();
            let _ = done.send(outcome.map_err(|error| error.message().to_string()));
        })
        .map_err(|error| error.to_string())?;
    result
        .recv()
        .map_err(|_| "The window closed before the server opened.".to_string())?
}
