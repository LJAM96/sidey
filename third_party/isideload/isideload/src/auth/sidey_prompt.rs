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
        .login(password, |params: TwoFactorCallbackParams| async move {
            Ok(tokio::task::spawn_blocking(move || request_code(&params))
                .await
                .unwrap_or(TwoFactorCallbackResponse::Abort))
        })
        .await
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
}
