### Added
- `pkg/secretservice`, an `api.SecretStore` that keeps credentials in the Linux Secret Service, such as GNOME Keyring. It stores, looks up and deletes secrets, and reports a locked keyring as `ErrLocked` instead of prompting.
