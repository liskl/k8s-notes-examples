# Wide on purpose, for the KV version pages: anything under both mounts, so that only the version is
# wrong.
path "secret/*" { capabilities = ["read", "list"] }
path "legacy/*" { capabilities = ["read", "list"] }
