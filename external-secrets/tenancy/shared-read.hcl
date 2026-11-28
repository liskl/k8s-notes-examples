# The platform's policy: read what every team shares, under secret/shared/, and nothing else.
path "secret/data/shared/*"     { capabilities = ["read"] }
path "secret/metadata/shared/*" { capabilities = ["read", "list"] }
