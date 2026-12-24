### Added
- `api.Secret`, with an in-memory `api.MemorySecret` that overwrites its bytes on `Zero`, and `api.MountWithSecrets` / `MountManager.MountWithSecrets`, which mount any driver with credentials kept out of the config map. Mounting with a plain config map is unchanged.
- `api.SecretStore` and `api.LoadSecrets`, the contract through which a host's credential store supplies a mount's secrets.
- `networkfs_mount_secrets` (and per-driver `_mount_secrets`) takes credentials as separate buffers that the caller owns and wipes.
