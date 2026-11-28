# A push policy one capability short: it may create and read, but not update. The first push already fails,
# because ESO writes the metadata first, and the data write after it is then an update.
path "secret/data/shop/pushed/*"     { capabilities = ["create", "read"] }
path "secret/metadata/shop/pushed/*" { capabilities = ["create", "read"] }
