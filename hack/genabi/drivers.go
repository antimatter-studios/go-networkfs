package main

// driver is one archive's spec: what its wrapper has that others lack. A
// field exists only where drivers really differ; everything else is the same
// text in the templates.
type driver struct {
	Name  string // package, directory and export prefix
	Title string // what comments call it
	Type  string // the api.Driver implementation

	Config      string   // the mount config, as its export documents it
	ConfigNotes []string // further lines under it

	// SecretKey is the config key its _mount_secrets export gives as an example.
	SecretKey string

	// MountTable is for a driver whose mount IDs each name a connection of
	// their own. Without it the archive has one driver, one mount at a time,
	// and the fault-injection exports that swap that driver.
	MountTable bool

	// Exports for the capabilities the driver implements.
	Checksum     bool // _checksum
	Symlinks     bool // _readlink, _symlink
	StatFS       bool // _statfs
	RenameOver   bool // _rename_over
	Thumbnails   bool // _get_thumbnail
	RefreshToken bool // _get_refresh_token
	Conditional  bool // the *_if exports and _same_revision
}

// NeedsErrors reports whether main.go tells one error from another.
func (d driver) NeedsErrors() bool {
	return d.Checksum || d.Symlinks || d.StatFS || d.RenameOver || d.Conditional
}

// drivers is every per-driver archive.
var drivers = []driver{
	{
		Name: "ftp", Title: "FTP", Type: "FTPDriver",
		Config:    `{"host":"...","port":"21","user":"...","pass":"...","root":"/","ftps":"false"}`,
		SecretKey: "pass",
		Checksum:  true,
	},
	{
		Name: "sftp", Title: "SFTP", Type: "SFTPDriver",
		Config:     `{"host":"...","port":"22","user":"...","pass":"...","root":"/","use_ssh_agent":"false"}`,
		SecretKey:  "pass",
		Symlinks:   true,
		StatFS:     true,
		RenameOver: true,
	},
	{
		Name: "smb", Title: "SMB", Type: "SMBDriver",
		Config:    `{"host":"...","port":"445","user":"...","pass":"...","share":"...","root":"/"}`,
		SecretKey: "pass",
	},
	{
		Name: "dropbox", Title: "Dropbox", Type: "DropboxDriver",
		Config:     `{"access_token":"..."}`,
		SecretKey:  "refresh_token",
		Thumbnails: true,
		Checksum:   true,
	},
	{
		Name: "webdav", Title: "WebDAV", Type: "WebDAVDriver",
		Config:      `{"url":"...","host":"...","port":"443","user":"...","pass":"...","path":"/prefix"}`,
		SecretKey:   "pass",
		MountTable:  true,
		Conditional: true,
		RenameOver:  true,
	},
	{
		Name: "gdrive", Title: "Google Drive", Type: "GDriveDriver",
		Config:     `{"client_id":"...","client_secret":"...","refresh_token":"...","access_token":"..."}`,
		SecretKey:  "client_secret",
		Thumbnails: true,
	},
	{
		Name: "s3", Title: "S3", Type: "S3Driver",
		Config:    `{"endpoint":"...","bucket":"...","access_key_id":"...","secret_access_key":"...", ...}`,
		SecretKey: "secret_access_key",
		Checksum:  true,
	},
	{
		Name: "onedrive", Title: "OneDrive", Type: "OneDriveDriver",
		Config:       `{"client_id":"...","client_secret":"...","refresh_token":"..."}`,
		ConfigNotes:  []string{"client_secret may be empty for PKCE public clients."},
		SecretKey:    "refresh_token",
		Thumbnails:   true,
		RefreshToken: true,
	},
}
