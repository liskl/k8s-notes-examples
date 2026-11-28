# Billing's policy: read billing's secrets in the KV v2 mount "secret", and nothing else.
path "secret/data/billing/*"     { capabilities = ["read"] }
path "secret/metadata/billing/*" { capabilities = ["read", "list"] }
