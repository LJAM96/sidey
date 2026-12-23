//! Install, verify or probe over a RemotePairing RSD tunnel.
//!
//! Usage:
//!   wireless install <signed.ipa>   install, then confirm from device inventory
//!   wireless verify <signed.ipa>    confirm only
//!   wireless probe                  check the tunnel reaches DEVICE_UDID
//!
//! The IPA is already signed by the signing worker. This binary has no Apple
//! account code, so installing cannot trigger a sign-in.
//!
//! Env: RSD_ADDR, RSD_PORT, DEVICE_UDID (all required)
//!
//! Success output (single JSON line on stdout):
//!   {"status":"ok","installed":true,"verified":true,"profile_expiry_at":"...",
//!    "signed_bundle_identifier":"..."}
use idevice::{RsdService, installation_proxy::InstallationProxyClient, rsd::RsdHandshake};
use std::{env, path::PathBuf};

use tracing::Level;
use tracing_subscriber::FmtSubscriber;

/// Read the ExpirationDate from an already-signed bundle's
/// embedded.mobileprovision, for install-only runs.
fn read_embedded_profile_expiry(bundle_dir: &std::path::Path) -> String {
    let data = std::fs::read(bundle_dir.join("embedded.mobileprovision"))
        .expect("pre-signed bundle lacks embedded.mobileprovision");
    let start = data
        .windows(6)
        .position(|w| w == b"<plist")
        .expect("no plist in embedded.mobileprovision");
    let end = data
        .windows(8)
        .rposition(|w| w == b"</plist>")
        .expect("unterminated plist in embedded.mobileprovision")
        + 8;
    let value: plist::Value =
        plist::Value::from_reader_xml(&data[start..end]).expect("profile plist parse failed");
    value
        .as_dictionary()
        .and_then(|d| d.get("ExpirationDate"))
        .and_then(|v| v.as_date())
        .map(|d| d.to_xml_format())
        .expect("profile lacks ExpirationDate")
}

async fn connect_target(host: std::net::IpAddr, port: u16) -> RsdHandshake {
    let stream = tokio::net::TcpStream::connect((host, port))
        .await
        .expect("Failed to connect to RSD tunnel");
    let handshake = RsdHandshake::new(stream)
        .await
        .expect("RSD handshake failed");
    let expected = env::var("DEVICE_UDID").expect("DEVICE_UDID is required");
    let actual = handshake
        .properties
        .get("UniqueDeviceID")
        .and_then(plist::Value::as_string);
    assert!(
        actual.is_some_and(|actual| actual.eq_ignore_ascii_case(&expected)),
        "RSD tunnel does not identify the requested device. Check pairing and tunnel settings."
    );
    handshake
}

async fn run_install_only(
    rsd_host: std::net::IpAddr,
    rsd_port: u16,
    app_path: PathBuf,
    verify_only: bool,
) {
    let app = isideload::sideload::application::Application::new(app_path)
        .unwrap_or_else(|e| panic!("failed to read app bundle: {e:?}"));
    let bundle_dir = app.bundle.bundle_dir.clone();
    let identifier = app
        .bundle
        .bundle_identifier()
        .expect("App bundle lacks an identifier");
    let version = |key| {
        app.bundle
            .app_info
            .get(key)
            .and_then(plist::Value::as_string)
    };
    let profile_expiry_at = read_embedded_profile_expiry(&bundle_dir);
    let mut handshake = connect_target(rsd_host, rsd_port).await;
    let mut provider = rsd_host;
    if !verify_only {
        isideload::sideload::install::install_app_rsd(
            &mut provider,
            &mut handshake,
            &bundle_dir,
            |progress| println!("Installing: {progress}%"),
        )
        .await
        .expect("Failed to install app on device over RSD");
    }

    let mut proxy = InstallationProxyClient::connect_rsd(&mut provider, &mut handshake)
        .await
        .expect("Could not access installation inventory");
    let apps = proxy
        .browse(None)
        .await
        .expect("Could not read installation inventory");
    let found = apps
        .iter()
        .filter_map(plist::Value::as_dictionary)
        .any(|entry| {
            entry
                .get("CFBundleIdentifier")
                .and_then(plist::Value::as_string)
                == Some(identifier)
                && ["CFBundleShortVersionString", "CFBundleVersion"]
                    .iter()
                    .all(|key| {
                        version(key).is_none_or(|expected| {
                            entry.get(*key).and_then(plist::Value::as_string) == Some(expected)
                        })
                    })
        });
    assert!(found, "Installed bundle and version could not be verified");
    println!(
        "{}",
        serde_json::json!({
            "status": "ok",
            "installed": true,
            "verified": true,
            "resigned": false,
            "profile_expiry_at": profile_expiry_at,
            "signed_bundle_identifier": identifier,
        })
    );
}

#[tokio::main]
async fn main() {
    rustls::crypto::ring::default_provider()
        .install_default()
        .expect("Failed to install rustls crypto provider");
    isideload::init().expect("Failed to initialize error reporting");
    let subscriber = FmtSubscriber::builder()
        .with_max_level(Level::INFO)
        .with_writer(std::io::stderr)
        .finish();
    tracing::subscriber::set_global_default(subscriber).expect("setting default subscriber failed");

    let args: Vec<String> = env::args().collect();
    let command = args.get(1).map(String::as_str);
    if !matches!(command, Some("install" | "verify" | "probe")) {
        eprintln!("usage: wireless install|verify <signed.ipa> | wireless probe");
        std::process::exit(2);
    }
    let rsd_host: std::net::IpAddr = env::var("RSD_ADDR")
        .expect("RSD_ADDR is required")
        .parse()
        .expect("RSD_ADDR must be an IP");
    let rsd_port: u16 = env::var("RSD_PORT")
        .expect("RSD_PORT is required")
        .parse()
        .expect("RSD_PORT must be a port");
    if command == Some("probe") {
        connect_target(rsd_host, rsd_port).await;
        return;
    }
    let app_path = PathBuf::from(args.get(2).expect("Please provide the signed IPA"));
    run_install_only(rsd_host, rsd_port, app_path, command == Some("verify")).await;
}
