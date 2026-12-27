mod state;
mod websocket;

use std::sync::Arc;
use web_time::SystemTime;

use base64::prelude::*;
use plist_macro::plist;
use reqwest::{
    ClientBuilder,
    header::{CONTENT_TYPE, HeaderMap, HeaderValue},
};
use reqwest_middleware::ClientBuilder as MwClientBuilder;
use rootcause::option_ext::OptionExt;
use rootcause::prelude::*;
use serde::Deserialize;
use sha2::{Digest, Sha256};
use tracing::{debug, info, warn};

use crate::anisette::remote_v3::websocket::AppWebSocket;
use crate::anisette::{AnisetteClientInfo, AnisetteData, AnisetteProvider};
use crate::anisette::{
    AnisetteDataResponse,
    remote_v3::{state::AnisetteState, websocket::WsMessage},
};
use crate::auth::grandslam::GrandSlam;
use crate::util::plist::PlistDataExtract;
use crate::util::storage::{SideloadingStorage, new_storage};

pub const DEFAULT_ANISETTE_V3_URL: &str = "https://ani.iloader.app";
pub const ANISETTE_STATE_KEY: &str = "ani_state"; // TODO: Incorporate hash of client info

pub struct RemoteV3AnisetteProvider {
    pub state: Option<AnisetteState>,
    active_state_key: Option<String>,
    url: String,
    storage: Box<dyn SideloadingStorage>,
    serial_number: String,
    client: reqwest_middleware::ClientWithMiddleware,
    websocket_proxy: Option<String>,
    client_info_override: Option<AnisetteClientInfo>,
}

impl RemoteV3AnisetteProvider {
    /// Create a new RemoteV3AnisetteProvider with the given URL and config path
    ///
    /// # Arguments
    /// - `url`: The URL of the remote anisette service
    /// - `storage`: The storage backend for anisette data
    /// - `serial_number`: The serial number of the device
    pub fn new(
        url: &str,
        storage: Box<dyn SideloadingStorage>,
        serial_number: String,
    ) -> Result<Self, Report> {
        Ok(Self {
            state: None,
            active_state_key: None,
            url: url.to_string(),
            storage,
            serial_number,
            client: Self::build_reqwest_client(None)?,
            websocket_proxy: None,
            client_info_override: sidey_client_info()?,
        })
    }

    pub fn set_websocket_proxy(mut self, websocket_proxy: Option<String>) -> Result<Self, Report> {
        self.websocket_proxy = websocket_proxy;
        self.client = Self::build_reqwest_client(self.websocket_proxy.clone())?;
        Ok(self)
    }

    fn build_reqwest_client(
        websocket_proxy: Option<String>,
    ) -> Result<reqwest_middleware::ClientWithMiddleware, Report> {
        if let Some(websocket_proxy) = websocket_proxy {
            use crate::auth::middleware::WasmProxyMiddleware;

            let client = ClientBuilder::new().build()?;

            Ok(MwClientBuilder::new(client)
                .with(WasmProxyMiddleware::new(websocket_proxy))
                .build())
        } else {
            let client = ClientBuilder::new().build()?;

            Ok(MwClientBuilder::new(client).build())
        }
    }

    pub fn default_provider() -> Result<Self, Report> {
        Self::new(
            DEFAULT_ANISETTE_V3_URL,
            Box::new(new_storage()),
            "0".to_string(),
        )
    }

    pub fn set_url(mut self, url: &str) -> RemoteV3AnisetteProvider {
        self.url = url.to_string();
        self
    }

    pub fn set_storage(mut self, storage: Box<dyn SideloadingStorage>) -> RemoteV3AnisetteProvider {
        self.storage = storage;
        self
    }

    /// Set the serial number of the fake Mac. This doesn't affect much but it does show up in the user's apple id settings.
    pub fn set_serial_number(mut self, serial_number: String) -> RemoteV3AnisetteProvider {
        self.serial_number = serial_number;
        self
    }

    /// Provide a custom client info string to use for anisette requests.
    /// If you supply None, the client info from the anisette server will be used instead.
    /// The client info is hardcoded by default because the current anisette server's client info is outdated.
    pub fn set_client_info_override(
        mut self,
        client_info_override: Option<AnisetteClientInfo>,
    ) -> RemoteV3AnisetteProvider {
        self.client_info_override = client_info_override;
        self
    }
}

#[cfg_attr(feature = "wasm", async_trait::async_trait(?Send))]
#[cfg_attr(not(feature = "wasm"), async_trait::async_trait)]
impl AnisetteProvider for RemoteV3AnisetteProvider {
    async fn get_anisette_data(&self) -> Result<AnisetteDataResponse, Report> {
        self.fetch_headers(None).await
    }

    async fn resync(&self, sim: &str) -> Result<AnisetteDataResponse, Report> {
        self.fetch_headers(Some(sim)).await
    }

    async fn get_client_info(&self) -> Result<AnisetteClientInfo, Report> {
        if let Some(client_info_override) = self.client_info_override.as_ref() {
            return Ok(client_info_override.clone());
        }
        let info = self
            .client
            .get(format!("{}/v3/client_info", self.url))
            .send()
            .await
            .context("Failed to request /v3/client_info from anisette server")?
            .error_for_status()
            .context("anisette server returned an error for /v3/client_info")?
            .json::<AnisetteClientInfo>()
            .await
            .context("Failed to parse /v3/client_info response")?;
        Ok(info)
    }

    async fn provision(&mut self, gs: &Arc<GrandSlam>, force_reset: bool) -> Result<(), Report> {
        self.get_client_info().await?;
        self.get_state(gs, force_reset).await?;
        Ok(())
    }

    fn refuse_identity(&mut self) -> bool {
        self.state = None;
        let Some(key) = self.active_state_key.take() else {
            return false;
        };
        match self.storage.delete(&key) {
            Ok(_) => true,
            Err(e) => {
                warn!("Couldn't delete the refused anisette identity {key}: {e}");
                // Never load the refused identity again; provision a new one
                // in its place on the next attempt.
                self.state = Some(AnisetteState::new());
                true
            }
        }
    }

    fn reset_anisette_state(&self) -> Result<bool, Report> {
        // Keys are scoped per provider and client identity, so forgetting the
        // legacy unscoped entry is all a synchronous caller can do here.
        self.storage.delete(ANISETTE_STATE_KEY)
    }
}

/// Client identity presented to Apple. Apple periodically starts rejecting
/// particular identities, so it can be overridden without rebuilding:
/// `current` (default) tracks upstream isideload/iLoader, `provider` asks the
/// anisette server, and `custom` reads SIDEY_ANISETTE_CLIENT_INFO and
/// SIDEY_ANISETTE_USER_AGENT.
fn sidey_client_info() -> Result<Option<AnisetteClientInfo>, Report> {
    let profile = std::env::var("SIDEY_ANISETTE_CLIENT_PROFILE").unwrap_or_default();
    match profile.as_str() {
        "" | "current" => Ok(Some(AnisetteClientInfo {
            client_info: "<MacBookPro17,1> <Mac OS X;27.2.1;26B131> <com.apple.AuthKit/1 (com.apple.akd/1.0)>".to_string(),
            user_agent: "akd/1.0 CFNetwork/3896.200.61 Darwin/27.2.0".to_string(),
        })),
        "provider" => Ok(None),
        "custom" => {
            let client_info = std::env::var("SIDEY_ANISETTE_CLIENT_INFO")
                .context("SIDEY_ANISETTE_CLIENT_INFO is required for the custom client profile")?;
            let user_agent = std::env::var("SIDEY_ANISETTE_USER_AGENT")
                .context("SIDEY_ANISETTE_USER_AGENT is required for the custom client profile")?;
            HeaderValue::from_str(&client_info)?;
            HeaderValue::from_str(&user_agent)?;
            Ok(Some(AnisetteClientInfo { client_info, user_agent }))
        }
        _ => Err(report!("Unrecognized anisette client profile")),
    }
}

impl RemoteV3AnisetteProvider {
    /// Provisioning is bound to both the server and the client identity it was
    /// created with. Reusing it after either changes makes Apple refuse sign-in,
    /// so each combination gets its own state.
    async fn state_key(&self) -> Result<String, Report> {
        let info = self.get_client_info().await?;
        let scope = format!("{}\n{}\n{}", self.url, info.client_info, info.user_agent);
        Ok(format!(
            "{ANISETTE_STATE_KEY}_{}",
            hex::encode(Sha256::digest(scope.as_bytes()))
        ))
    }

    async fn fetch_headers(&self, sim: Option<&str>) -> Result<AnisetteDataResponse, Report> {
        let Some(state) = self.state.as_ref() else {
            return Ok(AnisetteDataResponse::NeedsProvisioning);
        };

        let Some(adi_pb) = state.adi_pb.as_ref() else {
            return Ok(AnisetteDataResponse::NeedsProvisioning);
        };

        let client_info = self.get_client_info().await?;

        let mut body = serde_json::json!({
            "identifier": BASE64_STANDARD.encode(state.keychain_identifier),
            "adi_pb": BASE64_STANDARD.encode(adi_pb),
        });
        if let Some(sim) = sim {
            body["sim"] = serde_json::Value::String(sim.to_string());
            body["device_id"] = serde_json::Value::String(state.get_device_id());
            body["md_lu"] = serde_json::Value::String(hex::encode(state.get_md_lu()));
        }

        let headers = self
            .client
            .post(format!("{}/v3/get_headers", self.url))
            .header(CONTENT_TYPE, "application/json")
            .body(body.to_string())
            .send()
            .await?
            .error_for_status()?
            .json::<AnisetteHeaders>()
            .await?;

        match headers {
            AnisetteHeaders::Headers {
                machine_id,
                one_time_password,
                routing_info,
            } => Ok(AnisetteDataResponse::Data(AnisetteData {
                machine_id,
                one_time_password,
                routing_info,
                _device_description: client_info.client_info.clone(),
                device_unique_identifier: state.get_device_id(),
                _local_user_id: hex::encode(state.get_md_lu()),
                generated_at: SystemTime::now(),
            })),
            AnisetteHeaders::GetHeadersError { message } => {
                if message.contains("-45061") {
                    warn!("Server says anisette not provisioned");
                    return Ok(AnisetteDataResponse::IncorrectlyProvisioned);
                }
                Err(report!("Failed to get anisette headers").attach(message))
            }
        }
    }

    async fn get_state(
        &mut self,
        gs: &Arc<GrandSlam>,
        force_reset: bool,
    ) -> Result<&mut AnisetteState, Report> {
        let state_key = self.state_key().await?;
        self.active_state_key = Some(state_key.clone());
        if force_reset {
            warn!("Resetting anisette state");
            self.state = Some(AnisetteState::new());
        } else if self.state.is_none() {
            if let Ok(Some(state)) = &self.storage.retrieve_data(&state_key) {
                if let Ok(state) = plist::from_bytes(state) {
                    info!("Loaded existing anisette state");
                    self.state = Some(state);
                } else {
                    warn!("Failed to parse existing anisette state, starting fresh");
                    self.state = Some(AnisetteState::new());
                }
            } else {
                info!("No existing anisette state found");
                self.state = Some(AnisetteState::new());
            }
        }

        let state = self.state.as_mut().ok_or_report()?;
        if !state.is_provisioned() {
            info!("Provisioning required...");
            Self::provision(state, gs, &self.url, self.websocket_proxy.as_deref())
                .await
                .context("Failed to provision")?;
        }
        let buf = Vec::new();
        let mut writer = std::io::BufWriter::new(buf);
        plist::to_writer_xml(&mut writer, &state)?;
        self.storage.store_data(&state_key, &writer.into_inner()?)?;

        Ok(state)
    }

    async fn provisioning_headers(state: &AnisetteState) -> Result<HeaderMap, Report> {
        let mut headers = HeaderMap::new();
        headers.insert(
            "X-Apple-I-MD-LU",
            HeaderValue::from_str(&hex::encode(state.get_md_lu()))?,
        );
        // headers.insert(
        //     "X-Apple-I-Client-Time",
        //     HeaderValue::from_str(
        //         &Utc::now()
        //             .round_subsecs(0)
        //             .format("%+")
        //             .to_string()
        //             .replace("+00:00", "Z"),
        //     )?,
        // );
        // headers.insert("X-Apple-I-TimeZone", HeaderValue::from_static("UTC"));
        // headers.insert("X-Apple-Locale", HeaderValue::from_static("en_US"));
        headers.insert(
            "X-Mme-Device-Id",
            HeaderValue::from_str(&state.get_device_id())?,
        );

        Ok(headers)
    }
    async fn provision(
        state: &mut AnisetteState,
        gs: &Arc<GrandSlam>,
        url: &str,
        proxy_url: Option<&str>,
    ) -> Result<(), Report> {
        let start_provisioning = gs.get_url("midStartProvisioning")?;
        let end_provisioning = gs.get_url("midFinishProvisioning")?;

        let websocket_url = format!("{}/v3/provisioning_session", url)
            .replace("https://", "wss://")
            .replace("http://", "ws://");

        debug!("Starting provisioning at {}", websocket_url);
        // let (mut ws_stream, _) = timeout(
        //     Duration::from_secs(30),
        //     tokio_tungstenite::connect_async(&websocket_url),
        // )
        // .await
        // .map_err(|_| {
        //     report!("Timed out connecting to provisioning socket. Try a different anisette server.")
        // })
        // .context("Failed to connect to provisioning socket")?
        // .context("Failed to connect to provisioning socket")?;

        let mut ws = AppWebSocket::connect(&websocket_url, proxy_url)
            .await
            .context("Failed to connect to provisioning socket")?;

        debug!("Connected to provisioning socket");

        loop {
            let Some(msg) = ws.next().await else { continue };
            let msg = msg?;

            let text = match msg {
                WsMessage::Close => bail!("Provisioning socket closed unexpectedly"),
                WsMessage::Text(t) => t,
            };

            debug!("Received provisioning message: {}", text);
            let provision_msg: ProvisioningMessage = serde_json::from_str(&text)?;

            match provision_msg {
                ProvisioningMessage::GiveIdentifier => {
                    ws.send_text(
                        serde_json::json!({
                            "identifier": BASE64_STANDARD.encode(state.keychain_identifier),
                        })
                        .to_string(),
                    )
                    .await
                    .context("Failed to send identifier")?;
                }
                ProvisioningMessage::GiveStartProvisioningData => {
                    let body = plist!(dict {
                        "Header": {},
                        "Request": {}
                    });

                    let response = gs
                        .plist_request(
                            &start_provisioning,
                            &body,
                            Some(Self::provisioning_headers(state).await?),
                            None,
                        )
                        .await
                        .context("Failed to send start provisioning request")?;

                    let spim = response
                        .get_str("spim")
                        .context("Start provisioning response missing spim")?;

                    ws.send_text(
                        serde_json::json!({
                            "spim": spim,
                        })
                        .to_string(),
                    )
                    .await
                    .context("Failed to send start provisioning data")?;
                }
                ProvisioningMessage::GiveEndProvisioningData { cpim } => {
                    let body = plist!(dict {
                        "Header": {},
                        "Request": {
                            "cpim": cpim,
                        }
                    });

                    let response = gs
                        .plist_request(
                            &end_provisioning,
                            &body,
                            Some(Self::provisioning_headers(state).await?),
                            None,
                        )
                        .await
                        .context("Failed to send end provisioning request")?;

                    ws.send_text(
                        serde_json::json!({
                            "ptm": response
                                .get_str("ptm")
                                .context("End provisioning response missing ptm")?,
                            "tk": response
                                .get_str("tk")
                                .context("End provisioning response missing tk")?,
                        })
                        .to_string(),
                    )
                    .await
                    .context("Failed to send start provisioning data")?;
                }
                ProvisioningMessage::ProvisioningSuccess { adi_pb } => {
                    state.adi_pb = Some(BASE64_STANDARD.decode(adi_pb)?);
                    ws.close().await?;
                    info!("Provisioning successful");
                    break;
                }
                ProvisioningMessage::Timeout => bail!("Anisette provisioning timed out"),
                ProvisioningMessage::InvalidIdentifier => {
                    bail!("Anisette provisioning failed: invalid identifier")
                }
                ProvisioningMessage::StartProvisioningError { message } => {
                    return Err(
                        report!("Anisette provisioning failed: start provisioning error")
                            .attach(message),
                    );
                }
                ProvisioningMessage::EndProvisioningError { message } => {
                    return Err(
                        report!("Anisette provisioning failed: end provisioning error")
                            .attach(message),
                    );
                }
            }
        }

        Ok(())
    }
}

#[derive(Deserialize)]
#[serde(tag = "result")]
enum ProvisioningMessage {
    GiveIdentifier,
    GiveStartProvisioningData,
    GiveEndProvisioningData { cpim: String },
    ProvisioningSuccess { adi_pb: String },
    Timeout,
    InvalidIdentifier,
    StartProvisioningError { message: String },
    EndProvisioningError { message: String },
}

#[derive(Deserialize)]
#[serde(tag = "result")]
enum AnisetteHeaders {
    GetHeadersError {
        message: String,
    },
    Headers {
        #[serde(rename = "X-Apple-I-MD-M")]
        machine_id: String,
        #[serde(rename = "X-Apple-I-MD")]
        one_time_password: String,
        #[serde(rename = "X-Apple-I-MD-RINFO")]
        routing_info: String,
    },
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::util::storage::InMemoryStorage;

    fn test_provider(storage: Box<dyn SideloadingStorage>) -> RemoteV3AnisetteProvider {
        let _ = rustls::crypto::ring::default_provider().install_default();
        let mut provider =
            RemoteV3AnisetteProvider::new("https://ani.example", storage, "2".into()).unwrap();
        provider.client_info_override = Some(AnisetteClientInfo {
            client_info: "<test>".into(),
            user_agent: "test".into(),
        });
        provider.state = Some(AnisetteState {
            keychain_identifier: [1; 16],
            adi_pb: Some(vec![1, 2, 3]),
        });
        provider
    }

    #[tokio::test]
    async fn refusing_an_identity_forgets_its_scoped_state() {
        let mut provider = test_provider(Box::new(InMemoryStorage::new()));
        let gs = Arc::new(GrandSlam::for_tests(
            provider.client_info_override.clone().unwrap(),
            "http://127.0.0.1:1/gsService",
        ));
        let key = provider.state_key().await.unwrap();
        provider.get_state(&gs, false).await.unwrap();
        assert_eq!(provider.active_state_key.as_deref(), Some(key.as_str()));
        assert!(provider.storage.retrieve_data(&key).unwrap().is_some());

        assert!(provider.refuse_identity());
        assert!(provider.state.is_none());
        assert!(provider.active_state_key.is_none());
        assert!(provider.storage.retrieve_data(&key).unwrap().is_none());
        assert!(!provider.refuse_identity());
    }

    struct FailingDelete(InMemoryStorage);

    impl SideloadingStorage for FailingDelete {
        fn store(&self, key: &str, value: &str) -> Result<(), Report> {
            self.0.store(key, value)
        }
        fn retrieve(&self, key: &str) -> Result<Option<String>, Report> {
            self.0.retrieve(key)
        }
        fn delete(&self, _key: &str) -> Result<bool, Report> {
            Err(report!("delete failed"))
        }
    }

    #[tokio::test]
    async fn a_failed_delete_still_prevents_reusing_the_refused_identity() {
        let mut provider = test_provider(Box::new(FailingDelete(InMemoryStorage::new())));
        let gs = Arc::new(GrandSlam::for_tests(
            provider.client_info_override.clone().unwrap(),
            "http://127.0.0.1:1/gsService",
        ));
        provider.get_state(&gs, false).await.unwrap();

        assert!(provider.refuse_identity());
        assert!(provider.active_state_key.is_none());
        assert!(
            provider
                .state
                .as_ref()
                .is_some_and(|state| !state.is_provisioned())
        );
    }
}
