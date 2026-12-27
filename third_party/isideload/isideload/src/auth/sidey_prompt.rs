use std::io;
use std::path::Path;
use std::time::{Duration, Instant};

use serde_json::json;
use uuid::Uuid;

use rootcause::prelude::*;

use super::apple_account::{AppleAccount, TwoFactorCallbackParams, TwoFactorCallbackResponse};
use crate::{anisette::remote_v3::RemoteV3AnisetteProvider, util::storage::SideloadingStorage};

/// Sign in on behalf of the headless tools, routing 2FA through the worker.
///
/// Automatic 429 retries are disabled: upstream repeats the request with no
/// delay, which turns a rate limit into an account lock. The worker's own
/// backoff decides when to try again.
pub async fn sign_in(
    apple_id: &str,
    password: &str,
    anisette_url: &str,
    storage: Box<dyn SideloadingStorage>,
) -> Result<AppleAccount, Report> {
    let provider = RemoteV3AnisetteProvider::new(anisette_url, storage, "2".to_string())?;
    AppleAccount::builder(apple_id)
        .anisette_provider(provider)
        .err_429_retries(None)
        .identity_attempts(identity_attempts_from_env())
        .login(password, |params: TwoFactorCallbackParams| async move {
            Ok(tokio::task::spawn_blocking(move || request_code(&params))
                .await
                .unwrap_or(TwoFactorCallbackResponse::Abort))
        })
        .await
}

/// Unattended tools keep one identity attempt; the interactive App ID job sets
/// `SIDEY_ANISETTE_IDENTITY_ATTEMPTS=20` because a person can answer the code
/// Apple asks for a new identity.
fn identity_attempts_from_env() -> usize {
    parse_identity_attempts(std::env::var("SIDEY_ANISETTE_IDENTITY_ATTEMPTS").ok().as_deref())
}

fn parse_identity_attempts(raw: Option<&str>) -> usize {
    raw.and_then(|value| value.trim().parse::<usize>().ok())
        .unwrap_or(1)
        .clamp(1, crate::anisette::MAX_IDENTITIES)
}

pub fn request_code(params: &TwoFactorCallbackParams) -> TwoFactorCallbackResponse {
    if let Some(root) = std::env::var_os("SIDEY_SIGNING_PROMPT_DIR") {
        let path = Path::new(&root).join(Uuid::new_v4().to_string());
        if std::fs::create_dir(&path).is_err() {
            return TwoFactorCallbackResponse::Abort;
        }
        let method = if params.unknown {
            "choose_method"
        } else if params.sms {
            "sms"
        } else {
            "trusted_device"
        };
        let choices: Vec<_> = params
            .numbers
            .iter()
            .map(|number| json!({"id": number.id, "last_two_digits": number.last_two_digits}))
            .collect();
        let prompt = json!({"method": method, "numbers": choices});
        let temporary = path.join("prompt.tmp");
        if std::fs::write(&temporary, prompt.to_string()).is_err()
            || std::fs::rename(temporary, path.join("prompt.json")).is_err()
        {
            let _ = std::fs::remove_dir_all(&path);
            return TwoFactorCallbackResponse::Abort;
        }
        let deadline = Instant::now() + Duration::from_secs(180);
        while Instant::now() < deadline {
            if let Ok(answer) = std::fs::read_to_string(path.join("answer")) {
                let _ = std::fs::remove_dir_all(path);
                return interpret(answer.trim(), params);
            }
            std::thread::sleep(Duration::from_millis(500));
        }
        let _ = std::fs::remove_dir_all(path);
        return TwoFactorCallbackResponse::Abort;
    }

    eprintln!("Apple verification is required. Enter the code or 'cancel'.");
    let mut answer = String::new();
    if io::stdin().read_line(&mut answer).is_err() {
        return TwoFactorCallbackResponse::Abort;
    }
    interpret(answer.trim(), params)
}

fn interpret(answer: &str, params: &TwoFactorCallbackParams) -> TwoFactorCallbackResponse {
    match answer {
        "cancel" | "" => TwoFactorCallbackResponse::Abort,
        "d" => TwoFactorCallbackResponse::SendToDevices,
        "r" if !params.unknown => TwoFactorCallbackResponse::ResendCode,
        code if code.len() == 6 && code.bytes().all(|byte| byte.is_ascii_digit()) => {
            TwoFactorCallbackResponse::SubmitCode(code.to_owned())
        }
        _ => {
            if let Some(id) = answer
                .strip_prefix('p')
                .and_then(|value| value.parse::<u32>().ok())
            {
                if params.numbers.iter().any(|number| number.id == id) {
                    return TwoFactorCallbackResponse::SendSms(id);
                }
            }
            TwoFactorCallbackResponse::Abort
        }
    }
}

/// Map a failure to the stable category the control plane acts on.
pub fn classify(error: &Report) -> (String, String) {
    let message = format!("{error:?}").replace('\n', " ");
    let known = error
        .iter_reports()
        .find_map(|node| node.downcast_current_context::<crate::SideloadError>());
    let category = match known {
        Some(crate::SideloadError::DeveloperError(7460, _)) => "certificate",
        Some(crate::SideloadError::AuthWithMessage(_, _)) => "auth",
        _ => classify_message(&message),
    };
    (category.to_string(), message)
}

fn classify_message(message: &str) -> &'static str {
    let lower = message.to_lowercase();
    let any = |needles: &[&str]| needles.iter().any(|needle| lower.contains(needle));
    if any(&["grandslam", "url bag"]) && any(&["429", "503", "too many requests"]) {
        "apple_unavailable"
    } else if any(&["anisette", "provisioning socket", "failed to provision"]) {
        "anisette"
    } else if any(&["certificate identity", "maximum number of certificates", "csr"])
        || (lower.contains("certificate") && lower.contains("quota"))
    {
        "certificate"
    } else if any(&["log in", "login", "sign in", "two factor", "2fa", "verification code"]) {
        "auth"
    } else if any(&["provisioning profile", "app id"]) {
        "provisioning"
    } else if lower.contains("entitlement") {
        "entitlement"
    } else if any(&["failed to sign app", "codesign"]) {
        "codesign"
    } else if any(&["connect", "timeout", "timed out", "dns", "tls", "error sending request"]) {
        "network"
    } else {
        "other"
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn apple_rate_limits_are_not_reported_as_bad_credentials() {
        assert_eq!(
            classify_message("Failed to log in: Received error response from grandslam 503"),
            "apple_unavailable"
        );
        assert_eq!(
            classify_message("Failed to log in: Failed to get anisette data"),
            "anisette"
        );
        assert_eq!(classify_message("Failed to log in: bad password"), "auth");
        assert_eq!(
            classify_message("Not enough available app IDs. 1 is required"),
            "provisioning"
        );
    }

    #[test]
    fn identity_attempts_are_one_unless_asked() {
        assert_eq!(parse_identity_attempts(None), 1);
        assert_eq!(parse_identity_attempts(Some("")), 1);
        assert_eq!(parse_identity_attempts(Some("bogus")), 1);
        assert_eq!(parse_identity_attempts(Some("0")), 1);
        assert_eq!(parse_identity_attempts(Some("20")), 20);
        assert_eq!(
            parse_identity_attempts(Some("100")),
            crate::anisette::MAX_IDENTITIES
        );
    }
}

#[cfg(all(test, feature = "tokio-mt"))]
mod live {
    use super::*;
    use crate::{
        anisette::{AnisetteDataGenerator, AnisetteProvider},
        auth::grandslam::GrandSlam,
        util::storage::InMemoryStorage,
    };
    use std::sync::Arc;

    /// Checks a provider and client identity against Apple without an account:
    /// `ANISETTE_URL=https://… cargo test -p isideload -- --ignored provisions`
    #[tokio::test]
    #[ignore = "contacts Apple and an anisette provider"]
    async fn provisions_against_apple() {
        let _ = rustls::crypto::ring::default_provider().install_default();
        let url = std::env::var("ANISETTE_URL").expect("ANISETTE_URL");
        let provider =
            RemoteV3AnisetteProvider::new(&url, Box::new(InMemoryStorage::new()), "2".into())
                .unwrap();
        let info = provider.get_client_info().await.unwrap();
        let grandslam = Arc::new(GrandSlam::new(info, false, None).await.unwrap());
        let mut generator =
            AnisetteDataGenerator::new(Arc::new(tokio::sync::RwLock::new(provider)));
        generator.get_anisette_data(grandslam).await.unwrap();
    }

    /// Apple refuses client identities it dislikes with a 503 before looking at
    /// the account. A reserved address that cannot exist shows which it is.
    #[tokio::test]
    #[ignore = "contacts Apple and an anisette provider"]
    async fn login_endpoint_accepts_identity() {
        let _ = rustls::crypto::ring::default_provider().install_default();
        let url = std::env::var("ANISETTE_URL").expect("ANISETTE_URL");
        let error = sign_in(
            "sidey-probe@example.com",
            "not-a-password",
            &url,
            Box::new(InMemoryStorage::new()),
        )
        .await
        .err()
        .expect("a non-existent account must not sign in");
        let (category, message) = classify(&error);
        assert_eq!(category, "auth", "{message}");
    }
}
