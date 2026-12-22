### Added

- The per-driver archives export the optional capabilities their drivers
  implement, with the return codes of the `networkfs_*` functions:
  `sftp_rename_over` and `webdav_rename_over`; `dropbox_get_thumbnail`,
  `gdrive_get_thumbnail` and `onedrive_get_thumbnail`; and `<driver>_get_stats`
  in all eight.
