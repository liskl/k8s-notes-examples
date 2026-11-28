# The shop may write under secret/shop/pushed/ and nowhere else: create, read and update on the data and on
# the metadata, which every push needs, and delete, which deletionPolicy: Delete needs.
path "secret/data/shop/pushed/*"     { capabilities = ["create", "read", "update", "delete"] }
path "secret/metadata/shop/pushed/*" { capabilities = ["create", "read", "update", "delete"] }
