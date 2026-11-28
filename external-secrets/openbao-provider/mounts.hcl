# The line the openBao provider needs to check a store: read the mount's own settings (its type
# and KV version).
path "sys/mounts/secret" { capabilities = ["read"] }
