### Added

- **FTP pool size and keepalive are configurable.** `pool_size` sets the per-mount connection limit (default 5) and `keepalive_interval` sets how often idle pooled connections are kept alive with `PWD` (default 30s); a connection whose keepalive is rejected is closed and dropped, and invalid values are a config error.
