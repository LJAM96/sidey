// This file was made using https://github.com/Dadoum/Sideloader as a reference.
// I'm planning on redoing this later to better handle entitlements, extensions, etc, but it will do for now

use crate::SideloadError;
use crate::dev::app_ids::{AppId, AppIdsApi};
use crate::dev::developer_session::DeveloperSession;
use crate::dev::device_type::DeveloperDeviceType;
use crate::dev::teams::DeveloperTeam;
use crate::sideload::builder::ExtensionsBehavior;
use crate::sideload::bundle::Bundle;
use crate::sideload::cert_identity::CertificateIdentity;
use aes_gcm::{
    Aes256Gcm, Nonce,
    aead::{Aead, Generate, KeyInit},
};
use isideload_vfs::fs::File;
use rootcause::option_ext::OptionExt;
use rootcause::prelude::*;
use sha1::Digest;
use sha2::Sha256;
use std::io::Write;
use std::path::{Path, PathBuf};
use tracing::{info, warn};
use zip::ZipArchive;

static ALT_PAIRING_FILE: &str = "ALTPairingFile.dat";

/// The bits of an entry's mode an extracted file keeps: read, write and
/// execute for its owner, group and others. Its setuid, setgid and sticky bits
/// are left out: iOS refuses them in an app's container, which stopped
/// extraction with "Operation not permitted", and no app needs them.
const KEPT_MODE: u32 = 0o777;

/// Extracts `archive` into `dir`, setting only `KEPT_MODE`'s bits of each
/// file's mode, and always letting the owner read and write it: signing
/// rewrites files, and a read-only one (as a Windows zip's read-only attribute
/// comes out) would stop it. Unlike `ZipArchive::extract`, a path that would
/// leave `dir` by `..` or through a symbolic link is refused, and a link that
/// could lead out of `dir` is left out: see [`link_stays_inside`].
fn extract_archive<R: std::io::Read + std::io::Seek>(
    archive: &mut ZipArchive<R>,
    dir: &Path,
) -> Result<(), Report> {
    use std::io::Read;

    let root = std::fs::canonicalize(dir).context("Failed to find the extraction directory")?;
    let mut modes = Vec::new();
    for index in 0..archive.len() {
        let mut entry = archive
            .by_index(index)
            .context("Failed to read the archive's entry")?;
        let entry_name = entry
            .name()
            .map(|name| name.into_owned())
            .unwrap_or_else(|_| "<invalid entry name>".to_string());
        let Some(name) = entry.enclosed_name() else {
            bail!(SideloadError::InvalidBundle(format!(
                "The archive's entry {} would land outside the app",
                entry_name
            )));
        };
        let out = root.join(name);
        let parent = out.parent().unwrap_or(&root).to_path_buf();
        if !stays_inside(&root, &parent) {
            bail!(SideloadError::InvalidBundle(format!(
                "The archive's entry {} goes through a link out of the app",
                entry_name
            )));
        }
        isideload_vfs::fs::create_dir_all(&parent)
            .context("Failed to create a folder of the app")?;
        // A link an earlier entry left under this name would take the write
        // elsewhere.
        if isideload_vfs::fs::symlink_metadata(&out).is_ok_and(|meta| meta.is_symlink()) {
            isideload_vfs::fs::remove_file(&out).context("Failed to replace a link in the app")?;
        }
        if entry.is_dir() {
            isideload_vfs::fs::create_dir_all(&out)
                .context("Failed to create a folder of the app")?;
        } else if entry.is_symlink() {
            let mut target = String::new();
            entry
                .read_to_string(&mut target)
                .context("Failed to read a link in the archive")?;
            // Where the link really is: its entry's path may go through a link
            // to a folder nearer the root.
            let depth = std::fs::canonicalize(&parent)
                .ok()
                .and_then(|real| {
                    real.strip_prefix(&root)
                        .ok()
                        .map(|below| below.components().count())
                })
                .ok_or_else(|| {
                    SideloadError::InvalidBundle(format!(
                        "The archive's entry {} goes through a link out of the app",
                        entry_name
                    ))
                })?;
            if !link_stays_inside(&target, depth) {
                warn!(
                    "Left out the link {}: its target {target:?} could be outside the app",
                    entry_name
                );
                continue;
            }
            #[cfg(unix)]
            isideload_vfs::fs::symlink(&target, &out).context("Failed to create a link in the app")?;
            // Where links can't be made, the file holds its target, as zip does.
            #[cfg(not(unix))]
            isideload_vfs::fs::write(&out, target).context("Failed to write a file of the app")?;
        } else {
            let mut file = File::create(&out).context("Failed to create a file of the app")?;
            std::io::copy(&mut entry, &mut file).context("Failed to write a file of the app")?;
            if let Some(mode) = entry.unix_mode() {
                modes.push((out, mode));
            }
        }
    }
    #[cfg(unix)]
    for (path, mode) in modes {
        use std::os::unix::fs::PermissionsExt;

        std::fs::set_permissions(
            &path,
            std::fs::Permissions::from_mode(mode & KEPT_MODE | 0o600),
        )
        .context("Failed to set a file's permissions")?;
    }
    #[cfg(not(unix))]
    let _ = modes;
    Ok(())
}

/// True when a link to `target`, in a folder `depth` folders below the
/// extraction root, can only lead to somewhere under that root. Signing writes
/// `Info.plist`, `embedded.mobileprovision` and `ALTCertificate.p12` by name
/// into the app, following links, and the upload reads every file the same way:
/// a link out of the folder would have those overwrite, or send to the device,
/// a file that isn't the app's.
///
/// The target has to be relative, with every `..` before its first name and no
/// more of them than `depth`, which is the form of the links a bundle carries
/// (`Versions/Current/X`, `A`, `../Shared`). A `..` after a name isn't followed
/// from where it's written but from where that name leads, once it is a link
/// itself, so `a/../../x` can't be judged by reading it, and can't be judged by
/// following it either while later entries and signing still add to the app.
/// Without one, a target goes up from the folder the link is really in, by real
/// folders, and then only down, through names that are files, folders or links
/// held to the same rule, so it stays under the root whatever is added later.
/// An empty target leads nowhere and can't be made into a link.
fn link_stays_inside(target: &str, depth: usize) -> bool {
    use std::path::Component;

    if target.is_empty() {
        return false;
    }
    let mut ups = 0;
    let mut named = false;
    for component in Path::new(target).components() {
        match component {
            Component::CurDir => {}
            Component::ParentDir if !named => ups += 1,
            Component::Normal(_) => named = true,
            _ => return false,
        }
    }
    ups <= depth
}

/// True when the deepest part of `path` that exists is inside `root` once its
/// links are followed, so creating the rest of it can't land outside.
fn stays_inside(root: &Path, path: &Path) -> bool {
    let mut existing = path;
    loop {
        if let Ok(real) = std::fs::canonicalize(existing) {
            return real.starts_with(root);
        }
        match existing.parent() {
            Some(parent) => existing = parent,
            None => return false,
        }
    }
}

pub struct Application {
    pub bundle: Bundle,
    //pub temp_path: PathBuf,
}

impl Application {
    pub fn new(path: PathBuf) -> Result<Self, Report> {
        if !isideload_vfs::fs::metadata(&path).is_ok() {
            bail!(SideloadError::InvalidBundle(
                "Application path does not exist".to_string(),
            ));
        }

        let mut bundle_path = path.clone();
        //let mut temp_path = PathBuf::new();

        if isideload_vfs::fs::metadata(&bundle_path)?.is_file() {
            let temp_dir = isideload_vfs::fs::temp_dir();
            let temp_path = temp_dir.join(
                path.file_name()
                    .ok_or_report()?
                    .to_string_lossy()
                    .to_string()
                    + "_extracted",
            );
            if isideload_vfs::fs::metadata(&temp_path).is_ok() {
                isideload_vfs::fs::remove_dir_all(&temp_path)
                    .context("Failed to remove existing temporary directory")?;
            }
            isideload_vfs::fs::create_dir_all(&temp_path)
                .context("Failed to create temporary directory")?;

            let file = File::open(&path).context("Failed to open application archive")?;
            let mut archive =
                ZipArchive::new(file).context("Failed to open application archive")?;

            extract_archive(&mut archive, &temp_path)
                .context("Failed to extract application archive")?;

            let payload_folder = temp_path.join("Payload");
            if isideload_vfs::fs::metadata(&payload_folder).is_ok() && payload_folder.is_dir() {
                let app_dirs: Vec<_> = isideload_vfs::fs::read_dir(&payload_folder)
                    .context("Failed to read Payload directory")?
                    .filter_map(Result::ok)
                    .filter(|entry| entry.file_type().map(|ft| ft.is_dir()).unwrap_or(false))
                    .filter(|entry| entry.path().extension().is_some_and(|ext| ext == "app"))
                    .collect();
                if app_dirs.len() == 1 {
                    bundle_path = app_dirs[0].path();
                } else if app_dirs.is_empty() {
                    bail!(SideloadError::InvalidBundle(
                        "No .app directory found in Payload".to_string(),
                    ));
                } else {
                    bail!(SideloadError::InvalidBundle(
                        "Multiple .app directories found in Payload".to_string(),
                    ));
                }
            } else {
                // gather the directory contents as a string for debugging
                let mut contents = String::new();
                if isideload_vfs::fs::metadata(&temp_path).is_ok() && temp_path.is_dir() {
                    let entries = isideload_vfs::fs::read_dir(&temp_path)
                        .context("Failed to read temporary directory for error reporting")?;
                    for entry in entries.flatten() {
                        contents
                            .push_str(&format!("{}\n", entry.file_name().to_string_lossy()));
                    }
                }
                bail!(SideloadError::InvalidBundle(format!(
                    "No Payload directory found in the application archive, instead: {}",
                    contents
                ),));
            }
        }
        let bundle = Bundle::new(bundle_path)?;

        Ok(Application {
            bundle, /*temp_path*/
        })
    }

    pub fn get_special_app(&self) -> Option<SpecialApp> {
        let bundle_id = self.bundle.bundle_identifier().unwrap_or("");
        let special_app = match bundle_id {
            "com.rileytestut.AltStore" => Some(SpecialApp::AltStore),
            "com.SideStore.SideStore" => Some(SpecialApp::SideStore),
            "app.stik.store" => Some(SpecialApp::StikStore),
            _ => None,
        };
        if special_app.is_some() {
            return special_app;
        }

        if self
            .bundle
            .frameworks()
            .iter()
            .any(|f| f.bundle_identifier().unwrap_or("") == "com.SideStore.SideStore")
        {
            return Some(SpecialApp::SideStoreLc);
        }

        if bundle_id == "com.kdt.livecontainer" {
            return Some(SpecialApp::LiveContainer);
        }

        None
    }

    pub fn main_bundle_id(&self) -> Result<String, Report> {
        let str = self
            .bundle
            .bundle_identifier()
            .ok_or_report()
            .context("Failed to get main bundle identifier")?
            .to_string();

        Ok(str)
    }

    pub fn main_app_name(&self) -> Result<String, Report> {
        let str = self
            .bundle
            .bundle_name()
            .ok_or_report()
            .context("Failed to get main app name")?
            .to_string();

        Ok(str)
    }

    pub fn update_bundle_id(
        &mut self,
        main_app_bundle_id: &str,
        main_app_id_str: &str,
    ) -> Result<(), Report> {
        let extensions = self.bundle.app_extensions_mut();
        for ext in extensions.iter_mut() {
            if let Some(id) = ext.bundle_identifier() {
                if !(id.starts_with(main_app_bundle_id) && id.len() > main_app_bundle_id.len()) {
                    bail!(SideloadError::InvalidBundle(format!(
                        "Extension {} is not part of the main app bundle identifier: {}",
                        ext.bundle_name().unwrap_or("Unknown"),
                        id
                    )));
                } else {
                    ext.set_bundle_identifier(&format!(
                        "{}{}",
                        main_app_id_str,
                        &id[main_app_bundle_id.len()..]
                    ));
                }
            }
        }
        self.bundle.set_bundle_identifier(main_app_id_str);

        Ok(())
    }

    pub async fn register_app_ids(
        &self,
        mode: &ExtensionsBehavior,
        dev_session: &mut DeveloperSession,
        team: &DeveloperTeam,
        device_type: impl Into<Option<DeveloperDeviceType>> + Send,
    ) -> Result<Vec<AppId>, Report> {
        let mut bundles_with_app_id = vec![&self.bundle];

        match mode {
            ExtensionsBehavior::ReuseMain => {
                // nothing to do
            }
            ExtensionsBehavior::RegisterAll => {
                let extension_refs: Vec<_> = self.bundle.app_extensions().iter().collect();
                bundles_with_app_id.extend(extension_refs);
            }
        }

        let device_type: Option<DeveloperDeviceType> = device_type.into();
        let list_app_ids_response = dev_session
            .list_app_ids(team, device_type.clone())
            .await
            .context("Failed to list app IDs for the developer team")?;
        let app_ids_to_register = bundles_with_app_id
            .iter()
            .filter(|bundle| {
                let bundle_id = bundle.bundle_identifier().unwrap_or("");
                !list_app_ids_response
                    .app_ids
                    .iter()
                    .any(|app_id| app_id.identifier == bundle_id)
            })
            .collect::<Vec<_>>();

        if let Some(available) = list_app_ids_response.available_quantity {
            if available < 0 {
                warn!(
                    "Apple reports a negative number of available app IDs ({}), which shouldn't be possible.",
                    available
                );
                // Since the App IDs should never be negative in the first place, it might still be worth trying to register them anyways. Who knows.
            } else {
                // We only do the conversion if available is positive, else we get an integral conversion error
                if app_ids_to_register.len() > available.try_into()? {
                    bail!(
                        "Not enough available app IDs. {} {} required, but only {} {} available.",
                        app_ids_to_register.len(),
                        if app_ids_to_register.len() == 1 {
                            "is"
                        } else {
                            "are"
                        },
                        available,
                        if available == 1 { "is" } else { "are" }
                    );
                }
            }
        }

        for bundle in app_ids_to_register {
            let id = bundle.bundle_identifier().unwrap_or("");
            let name = bundle.bundle_name().unwrap_or("");
            dev_session.add_app_id(team, name, id, device_type.clone()).await?;
        }
        let list_app_id_response = dev_session.list_app_ids(team, device_type).await?;
        let app_ids: Vec<_> = list_app_id_response
            .app_ids
            .into_iter()
            .filter(|app_id| {
                bundles_with_app_id
                    .iter()
                    .any(|bundle| app_id.identifier == bundle.bundle_identifier().unwrap_or(""))
            })
            .collect();

        info!("Registered app IDs");
        Ok(app_ids)
    }

    pub async fn apply_special_app_behavior(
        &mut self,
        special: &Option<SpecialApp>,
        group_identifier: &str,
        cert: &CertificateIdentity,
        pairing_file: Option<&[u8]>,
        device_udid: Option<&str>,
        sidey_source_url: Option<&str>,
    ) -> Result<(), Report> {
        let Some(special) = special.as_ref() else {
            return Ok(());
        };

        if matches!(
            special,
            SpecialApp::SideStoreLc
                | SpecialApp::SideStore
                | SpecialApp::AltStore
                | SpecialApp::StikStore
                | SpecialApp::LiveContainer
        ) {
            if !matches!(special, SpecialApp::StikStore) {
                self.bundle.app_info.insert(
                    "ALTAppGroups".to_string(),
                    plist::Value::Array(vec![plist::Value::String(group_identifier.to_string())]),
                );
                let extensions = self.bundle.app_extensions_mut();
                for ext in extensions.iter_mut() {
                    ext.app_info.insert(
                        "ALTAppGroups".to_string(),
                        plist::Value::Array(vec![plist::Value::String(
                            group_identifier.to_string(),
                        )]),
                    );
                }
            }
            info!("Injecting certificate for {}", special);

            let target_bundle =
                match special {
                    SpecialApp::SideStoreLc => self.bundle.frameworks_mut().iter_mut().find(|fw| {
                        fw.bundle_identifier().unwrap_or("") == "com.SideStore.SideStore"
                    }),
                    _ => Some(&mut self.bundle),
                };

            if let Some(target_bundle) = target_bundle {
                let id_key = match special {
                    SpecialApp::StikStore => "MachineID",
                    _ => "ALTCertificateID",
                };
                let cert_file_names: Vec<&str> = match special {
                    SpecialApp::StikStore => vec!["Certificate.p12"],
                    SpecialApp::LiveContainer => vec!["ALTCertificate.p12", "Certificate.p12"],
                    _ => vec!["ALTCertificate.p12"],
                };
                target_bundle.app_info.insert(
                    id_key.to_string(),
                    plist::Value::String(cert.get_serial_number()),
                );

                let p12_bytes = cert
                    .as_p12(&cert.machine_id)
                    .await
                    .context("Failed to encode cert as p12")?;

                for cert_file_name in cert_file_names {
                    let alt_cert_path = target_bundle.bundle_dir.join(cert_file_name);
                    let mut file = isideload_vfs::fs::File::create(&alt_cert_path)
                        .context(format!("Failed to create {}", cert_file_name))?;
                    file.write_all(&p12_bytes)
                        .context(format!("Failed to write {}", cert_file_name))?;
                }

                // Pre-seed Sidey's self-hosted source URL so LiveContainer can
                // discover the signing host's app repository on first launch.
                if matches!(special, SpecialApp::LiveContainer) {
                    if let Some(source_url) = sidey_source_url {
                        target_bundle.app_info.insert(
                            "SideySourceURL".to_string(),
                            plist::Value::String(source_url.to_string()),
                        );
                        let source_json = serde_json::json!({
                            "source": "Sidey",
                            "sourceURL": source_url,
                        });
                        isideload_vfs::fs::write(
                            target_bundle.bundle_dir.join("SideySource.json"),
                            source_json.to_string(),
                        )
                        .context("Failed to write SideySource.json")?;
                    }
                }
            }
        }

        if matches!(special, SpecialApp::AltStore) {
            if let Some(pairing_file) = pairing_file {
                info!("Injecting pairing file for AltStore");

                let key_bytes = Sha256::digest(cert.machine_id.as_bytes());

                let cipher = Aes256Gcm::new(&key_bytes);

                let nonce = Nonce::generate();
                let ciphertext = cipher.encrypt(&nonce, pairing_file)?;

                let mut sealed_box = Vec::with_capacity(nonce.len() + ciphertext.len());
                sealed_box.extend_from_slice(&nonce);
                sealed_box.extend_from_slice(&ciphertext);

                let mut file =
                    isideload_vfs::fs::File::create(self.bundle.bundle_dir.join(ALT_PAIRING_FILE))
                        .context(format!("Failed to create {}", ALT_PAIRING_FILE))?;
                file.write_all(&sealed_box)
                    .context(format!("Failed to write {}", ALT_PAIRING_FILE))?;
            } else {
                warn!(
                    "Pairing file is required for AltStore remote AltServer setup, but was not provided"
                )
            }

            if let Some(device_udid) = device_udid {
                self.bundle.app_info.insert(
                    "ALTDeviceId".to_string(),
                    plist::Value::String(device_udid.to_string()),
                );
            } else {
                warn!(
                    "Device UDID is required for AltStore remote AltServer setup, but was not provided"
                )
            }
        }
        Ok(())
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum SpecialApp {
    SideStore,
    SideStoreLc,
    LiveContainer,
    AltStore,
    StikStore,
}

// impl display
impl std::fmt::Display for SpecialApp {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            SpecialApp::SideStore => write!(f, "SideStore"),
            SpecialApp::SideStoreLc => write!(f, "SideStore+LiveContainer"),
            SpecialApp::LiveContainer => write!(f, "LiveContainer"),
            SpecialApp::AltStore => write!(f, "AltStore"),
            SpecialApp::StikStore => write!(f, "StikStore"),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Write;

    /// An Info.plist that holds only a bundle ID.
    fn info_plist(bundle_id: &str) -> Vec<u8> {
        let mut dict = plist::Dictionary::new();
        dict.insert("CFBundleIdentifier".into(), bundle_id.into());
        let mut out = Vec::new();
        plist::to_writer_xml(&mut out, &dict).unwrap();
        out
    }

    fn temp_root(label: &str) -> PathBuf {
        let root = std::env::temp_dir().join(format!(
            "isideload-{label}-{}",
            uuid::Uuid::new_v4()
        ));
        std::fs::create_dir_all(&root).unwrap();
        root
    }

    /// `Application::new` extracts `<ipa file name>_extracted` in the temp dir.
    fn extraction_dir(ipa: &Path) -> PathBuf {
        std::env::temp_dir().join(format!(
            "{}_extracted",
            ipa.file_name().unwrap().to_string_lossy()
        ))
    }

    /// Writes `entries` to an IPA with a unique name in a new temp directory,
    /// then ORs `extra` into the mode the central directory gives the entry
    /// named `marked`, which `SimpleFileOptions::unix_permissions` can't set.
    /// Returns the directory and the IPA.
    fn ipa_with(
        entries: &[(&str, &[u8], u32)],
        marked: &str,
        extra: u32,
    ) -> (PathBuf, PathBuf) {
        let root = temp_root("modes");
        let ipa = root.join(format!("Modes-{}.ipa", uuid::Uuid::new_v4()));
        let mut zip = zip::ZipWriter::new(File::create(&ipa).unwrap());
        for (name, data, mode) in entries {
            let options = zip::write::SimpleFileOptions::default().unix_permissions(*mode);
            zip.start_file(*name, options).unwrap();
            zip.write_all(data).unwrap();
        }
        zip.finish().unwrap();

        // Central directory header: signature, …, name length at 28, external
        // attributes (mode << 16) at 38, name at 46.
        let mut bytes = std::fs::read(&ipa).unwrap();
        let mut at = 0;
        let mut patched = false;
        while let Some(found) = bytes[at..].windows(4).position(|w| w == b"PK\x01\x02") {
            let header = at + found;
            let name_len =
                u16::from_le_bytes([bytes[header + 28], bytes[header + 29]]) as usize;
            if &bytes[header + 46..header + 46 + name_len] == marked.as_bytes() {
                let attrs = u32::from_le_bytes(
                    bytes[header + 38..header + 42].try_into().unwrap(),
                );
                bytes[header + 38..header + 42]
                    .copy_from_slice(&(attrs | extra << 16).to_le_bytes());
                patched = true;
            }
            at = header + 4;
        }
        assert!(patched, "no central directory entry for {marked}");
        std::fs::write(&ipa, bytes).unwrap();
        (root, ipa)
    }

    /// Extracts an archive of `links` (name, target) and `files` (name,
    /// content), in that order, into `<root>/unpacked`.
    fn extract_links(links: &[(&str, &str)], files: &[(&str, &[u8])]) -> (PathBuf, PathBuf) {
        let root = temp_root("link");
        let unpacked = root.join("unpacked");
        isideload_vfs::fs::create_dir_all(&unpacked).unwrap();
        let ipa = root.join(format!("Link-{}.ipa", uuid::Uuid::new_v4()));
        let mut zip = zip::ZipWriter::new(File::create(&ipa).unwrap());
        let options = zip::write::SimpleFileOptions::default();
        for (name, target) in links {
            zip.add_symlink(*name, *target, options).unwrap();
        }
        for (name, content) in files {
            zip.start_file(*name, options).unwrap();
            zip.write_all(content).unwrap();
        }
        zip.finish().unwrap();
        let mut archive = zip::ZipArchive::new(File::open(&ipa).unwrap()).unwrap();
        extract_archive(&mut archive, &unpacked).unwrap();
        (root, unpacked)
    }

    fn is_link(path: &Path) -> bool {
        std::fs::symlink_metadata(path).is_ok_and(|meta| meta.is_symlink())
    }

    /// An IPA whose binary carries setuid and setgid stopped with "Operation
    /// not permitted" on iOS, which refuses those bits in an app's container.
    /// They're left out now, and a read-only file comes out writable by its
    /// owner, as signing needs.
    #[test]
    fn extracts_without_setuid_setgid_or_read_only_modes() {
        use std::os::unix::fs::PermissionsExt;
        let info = info_plist("com.example.t");
        let (root, ipa) = ipa_with(
            &[
                ("Payload/T.app/Info.plist", &info, 0o644),
                ("Payload/T.app/T", b"binary", 0o755),
                ("Payload/T.app/ReadOnly.txt", b"text", 0o444),
            ],
            "Payload/T.app/T",
            0o7000,
        );
        let mut archive = zip::ZipArchive::new(File::open(&ipa).unwrap()).unwrap();
        let stored = archive.by_name("Payload/T.app/T").unwrap().unix_mode().unwrap();
        // The archive carries the special bits in its headers; zip 9 masks
        // them while reading, and extraction keeps them out too.
        assert_eq!(stored & 0o7777, 0o755);
        drop(archive);

        let app = Application::new(ipa.clone()).unwrap();
        let dir = app.bundle.bundle_dir.clone();
        let mode = |name: &str| {
            std::fs::metadata(dir.join(name))
                .unwrap()
                .permissions()
                .mode()
                & 0o7777
        };
        assert_eq!(mode("T"), 0o755);
        assert_eq!(mode("ReadOnly.txt"), 0o644);
        assert_eq!(mode("Info.plist"), 0o644);
        assert_eq!(std::fs::read(dir.join("T")).unwrap(), b"binary");
        let _ = std::fs::remove_dir_all(extraction_dir(&ipa));
        let _ = std::fs::remove_dir_all(&root);
    }

    /// An entry can't be written through a link that leads out of the app. The
    /// archive can't make such a link any more, so one is put in the folder
    /// first to reach the refusal; the archive's own is left out, and what was
    /// to go through it lands in the app.
    #[cfg(unix)]
    #[test]
    fn refuses_to_write_through_a_link_out_of_the_app() {
        let root = temp_root("through-link");
        let outside = root.join("outside");
        std::fs::create_dir_all(&outside).unwrap();
        let ipa = root.join(format!("Link-{}.ipa", uuid::Uuid::new_v4()));
        let mut zip = zip::ZipWriter::new(File::create(&ipa).unwrap());
        let options = zip::write::SimpleFileOptions::default();
        zip.add_symlink("Payload/T.app/out", outside.to_string_lossy(), options)
            .unwrap();
        // A link that stays inside works as before.
        zip.add_symlink("Payload/T.app/Current", "Versions/A", options)
            .unwrap();
        zip.start_file("Payload/T.app/out/Evil/evil.txt", options)
            .unwrap();
        zip.write_all(b"evil").unwrap();
        zip.finish().unwrap();

        // The same file with no link entry before it, which would replace
        // the one put here.
        let through = root.join("Through.ipa");
        let mut zip = zip::ZipWriter::new(File::create(&through).unwrap());
        zip.start_file("Payload/T.app/out/Evil/evil.txt", options)
            .unwrap();
        zip.write_all(b"evil").unwrap();
        zip.finish().unwrap();
        let planted = root.join("planted");
        std::fs::create_dir_all(planted.join("Payload/T.app")).unwrap();
        std::os::unix::fs::symlink(&outside, planted.join("Payload/T.app/out")).unwrap();
        let mut archive = zip::ZipArchive::new(File::open(&through).unwrap()).unwrap();
        assert!(extract_archive(&mut archive, &planted).is_err());
        assert!(!outside.join("Evil").exists());

        let unpacked = root.join("unpacked");
        std::fs::create_dir_all(&unpacked).unwrap();
        let mut archive = zip::ZipArchive::new(File::open(&ipa).unwrap()).unwrap();
        extract_archive(&mut archive, &unpacked).unwrap();
        let app = unpacked.join("Payload/T.app");
        assert!(is_link(&app.join("Current")));
        assert!(!is_link(&app.join("out")));
        assert_eq!(std::fs::read(app.join("out/Evil/evil.txt")).unwrap(), b"evil");
        assert!(!outside.join("Evil").exists());
        let _ = std::fs::remove_dir_all(&root);
    }

    /// A link to an absolute path is left out, whether the path is outside the
    /// extraction folder or not, as is one with no target, and the rest of the
    /// app is extracted.
    #[test]
    fn leaves_out_a_link_with_an_absolute_target() {
        let root = temp_root("absolute-target");
        let secret = root.join("pairing.plist");
        std::fs::write(&secret, b"secret").unwrap();
        let secret_path = secret.to_string_lossy().into_owned();
        let info = info_plist("com.example.t");
        let (unpack_root, unpacked) = extract_links(
            &[
                (
                    "Payload/T.app/embedded.mobileprovision",
                    secret_path.as_str(),
                ),
                ("Payload/T.app/a.dat", "/etc/hosts"),
                ("Payload/T.app/empty", ""),
            ],
            &[("Payload/T.app/Info.plist", &info)],
        );
        let app = unpacked.join("Payload/T.app");
        assert!(std::fs::symlink_metadata(app.join("embedded.mobileprovision")).is_err());
        assert!(std::fs::symlink_metadata(app.join("a.dat")).is_err());
        assert!(std::fs::symlink_metadata(app.join("empty")).is_err());
        assert!(app.join("Info.plist").is_file());

        // What signing does next lands in the app.
        std::fs::write(app.join("embedded.mobileprovision"), b"profile").unwrap();
        assert_eq!(std::fs::read(&secret).unwrap(), b"secret");
        let _ = std::fs::remove_dir_all(&root);
        let _ = std::fs::remove_dir_all(&unpack_root);
    }

    /// A relative link is left out when it climbs out of the extraction folder:
    /// by more `..` than the folder it's in is deep, by fewer when it's reached
    /// through a link to a folder nearer the root, or by a `..` after a name.
    #[test]
    fn leaves_out_a_relative_link_that_escapes() {
        let (root, unpacked) = extract_links(
            &[
                // `<root>` stands in for the app's container: three `..` from
                // `Payload/T.app` reach it.
                (
                    "Payload/T.app/embedded.mobileprovision",
                    "../../../pairing.plist",
                ),
                ("Payload/T.app/Frameworks/up", "../.."),
                (
                    "Payload/T.app/Frameworks/up/through",
                    "../../pairing.plist",
                ),
                (
                    "Payload/T.app/back",
                    "Frameworks/../../../../pairing.plist",
                ),
                (
                    "Payload/T.app/Frameworks/turn",
                    "up/../../pairing.plist",
                ),
            ],
            &[("Payload/T.app/Frameworks/keep", b"kept")],
        );
        let secret = root.join("pairing.plist");
        std::fs::write(&secret, b"secret").unwrap();
        let app = unpacked.join("Payload/T.app");
        // Stays inside, so it's kept: it leads to `Payload`.
        assert!(is_link(&app.join("Frameworks/up")));
        for left_out in [
            app.join("embedded.mobileprovision"),
            unpacked.join("Payload/through"),
            app.join("back"),
            app.join("Frameworks/turn"),
        ] {
            assert!(
                std::fs::symlink_metadata(&left_out).is_err(),
                "{left_out:?}"
            );
        }

        std::fs::write(app.join("embedded.mobileprovision"), b"profile").unwrap();
        assert_eq!(std::fs::read(&secret).unwrap(), b"secret");
        let _ = std::fs::remove_dir_all(&root);
        let _ = std::fs::remove_dir_all(&unpacked);
    }

    /// The links a bundle carries, relative and inside it, come out as they
    /// were: a versioned framework's, and one that goes up to a shared folder.
    #[test]
    fn keeps_relative_links_that_stay_inside() {
        let framework = "Payload/T.app/Frameworks/X.framework";
        let links = [
            (format!("{framework}/Versions/Current"), "A"),
            (format!("{framework}/X"), "Versions/Current/X"),
            (format!("{framework}/Resources"), "./Versions/Current/Resources/"),
            (
                "Payload/T.app/PlugIns/W.appex/Shared".to_string(),
                "../../Shared",
            ),
            ("Payload/T.app/top".to_string(), "../.."),
        ];
        let links: Vec<(&str, &str)> = links
            .iter()
            .map(|(name, target)| (name.as_str(), *target))
            .collect();
        let binary = format!("{framework}/Versions/A/X");
        let resource = format!("{framework}/Versions/A/Resources/Info.plist");
        let (root, unpacked) = extract_links(
            &links,
            &[
                (&binary, b"binary"),
                (&resource, b"info"),
                ("Payload/T.app/Shared/data", b"shared"),
            ],
        );
        for (name, target) in &links {
            assert_eq!(
                std::fs::read_link(unpacked.join(name)).unwrap(),
                Path::new(target),
                "{name}"
            );
        }
        let framework = unpacked.join(framework);
        assert_eq!(std::fs::read(framework.join("X")).unwrap(), b"binary");
        assert_eq!(
            std::fs::read(framework.join("Resources/Info.plist")).unwrap(),
            b"info"
        );
        assert_eq!(
            std::fs::read(unpacked.join("Payload/T.app/PlugIns/W.appex/Shared/data")).unwrap(),
            b"shared"
        );
        assert_eq!(
            unpacked
                .join("Payload/T.app/top")
                .canonicalize()
                .unwrap(),
            unpacked.canonicalize().unwrap()
        );
        let _ = std::fs::remove_dir_all(&root);
        let _ = std::fs::remove_dir_all(&unpacked);
    }

    /// An entry named with `..` is refused before anything is written to it.
    #[test]
    fn refuses_an_entry_path_outside_the_app() {
        let root = temp_root("traversal");
        let ipa = root.join(format!("Traversal-{}.ipa", uuid::Uuid::new_v4()));
        let mut zip = zip::ZipWriter::new(File::create(&ipa).unwrap());
        zip.start_file(
            "Payload/T.app/Info.plist",
            zip::write::SimpleFileOptions::default(),
        )
        .unwrap();
        zip.write_all(&info_plist("com.example.t")).unwrap();
        zip.finish().unwrap();

        // The writer won't make such a name, so swap it in the headers after.
        let original = b"Payload/T.app/Info.plist";
        let escaping = b"../sidey-traversal-out1x";
        assert_eq!(original.len(), escaping.len());
        let mut bytes = std::fs::read(&ipa).unwrap();
        let mut replaced = 0;
        let mut at = 0;
        while let Some(found) = bytes[at..].windows(original.len()).position(|w| w == original) {
            let pos = at + found;
            bytes[pos..pos + escaping.len()].copy_from_slice(escaping);
            at = pos + escaping.len();
            replaced += 1;
        }
        // One in the local file header and one in the central directory.
        assert_eq!(replaced, 2);
        std::fs::write(&ipa, bytes).unwrap();

        assert!(Application::new(ipa.clone()).is_err());
        assert!(
            !std::env::temp_dir()
                .join("sidey-traversal-out1x")
                .exists()
        );
        let _ = std::fs::remove_dir_all(extraction_dir(&ipa));
        let _ = std::fs::remove_dir_all(&root);
    }
}
