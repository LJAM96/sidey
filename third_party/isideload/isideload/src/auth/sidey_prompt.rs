use std::io;
use std::path::Path;
use std::time::{Duration, Instant};

use serde_json::json;
use uuid::Uuid;

use super::apple_account::{TwoFactorCallbackParams, TwoFactorCallbackResponse};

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
