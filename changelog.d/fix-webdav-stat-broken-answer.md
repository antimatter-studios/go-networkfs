### Fixed

- **A broken WebDAV answer about one resource is an ordinary error.** Where the server's answer was cut short, unreadable or described nothing, `Stat` and `Mkdir` failed only by panicking and recovering, with a stack on stderr, a conditional rename could take the resource to exist, and a conditional save could fail with the same panic. An answer cut off after the resource, which was accepted, is now refused too.
