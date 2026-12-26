### Added

- **SMB mounts can require SMB3 encryption.** `smb_encrypt=required` fails
  closed when the server does not negotiate encryption. The default,
  `smb_encrypt=off`, keeps existing plaintext mounts working while still
  honouring servers that enable or require encryption; invalid values are
  refused before dialing.
