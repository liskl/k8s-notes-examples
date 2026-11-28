# Read the shop's secrets in the KV v2 mount "secret", and nothing else.
path "secret/data/shop/*"     { capabilities = ["read"] }
path "secret/metadata/shop/*" { capabilities = ["read", "list"] }
