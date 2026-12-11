# meow glossary

- **Install plan** — the chosen stack settings and ordered optional work shown for review before a fresh install. Each optional choice carries its reviewed settings. The core install plan is the subset used to provision and finalize the stack.
- **Status report** — a snapshot of the configured host and observed runtime health. Text, JSON, and the terminal dashboard present that snapshot.
- **Checked release** — the edition and architecture archive identified by an update check, with the checksum that installation must verify.
- **Pending release installation** — an approved **Checked release** whose binary replacement or server finalization is still in progress.
- **Release publication** — making the notes and verified archives for a version tag public on GitHub.
- **Panel setup** — the panel choices reviewed before installation, including administrator credentials, optional nginx Basic Auth, and requested panel access. When HTTPS needs a new certificate, review can include DNS observations and the choice to defer certificate issuance.
- **Panel access** — the requested HTTP or HTTPS mode together with the resulting configured URL or pending HTTPS state. A DNS check is an observation used during setup.
- **Panel startup** — bringing the panel and its dependencies up and confirming that the panel can respond to requests. Startup can complete while **Panel access** is still pending HTTPS.
- **PHP catalog** — the versions known for a host, with upstream lifecycle and the repository evidence available for each version.
- **Legacy PHP** — a PHP version past upstream support. Installation requires a verified package recipe and explicit operator acknowledgement.
- **Isolated site** — a site with its own system account and directory tree. An isolated PHP site also has its own PHP-FPM pool.
- **Serving configuration** — the nginx vhost, optional HTTP authentication, and optional PHP-FPM pool that make an **isolated site** available over HTTP or HTTPS.
- **Panel site creation** — preparing an **isolated site**’s account and directory tree, installing its application when requested, applying its **Serving configuration**, and recording the site in the panel. An interrupted creation can resume the same attempt.
- **Isolated site removal** — retiring an **Isolated site**’s Serving configuration, schedules, and system account. The operator can also delete the site folder. Databases and backups are managed separately.
- **Site HTTPS setup** — the process of finding or obtaining a certificate and enabling HTTPS in an **isolated site**’s **Serving configuration**. It can start during site creation, during an application install, or from an existing site.
- **Managed site schedule** — a recurring task configured by meow for an **isolated site**, such as the Laravel scheduler or a script scheduled in the panel.
- **Database registry** — the databases, accounts identified by username and host, and grants that the panel can manage. The ownership ledger records which live objects meow owns.
