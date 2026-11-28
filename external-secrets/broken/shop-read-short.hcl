# shop-read one path short: the database secret only. The API key's path is missing.
path "secret/data/shop/db"    { capabilities = ["read"] }
path "secret/metadata/shop/*" { capabilities = ["read", "list"] }
