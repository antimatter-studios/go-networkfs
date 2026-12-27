### Added

- **A OneDrive refresh token rotated during a mount can be read back.**
  `OneDriveDriver.RefreshToken` (and the optional `api.RefreshTokenProvider`)
  returns the current token, and `networkfs_get_refresh_token` /
  `onedrive_get_refresh_token` expose it over the C ABI, so a host can store
  the rotated token and mount again with it.
