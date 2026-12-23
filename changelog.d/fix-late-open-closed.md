### Fixed
- A file that the server opens after the call's context has ended is closed, and an upload is aborted, so it no longer keeps its remote handle or an unmounted mount's connection open.
