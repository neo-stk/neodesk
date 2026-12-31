# shellcheck shell=bash
# What up.sh and next.sh share; both read this file.

# password prints a random password: Wazuh 4.x takes 8 to 64 characters
# with upper and lower case, a digit and a symbol, 5.0 takes 12 to 64 from
# A-Z a-z 0-9 and . , _ + : @ % ^ = ~ -, with every class in it.
password() {
    printf '%s%s' "$(openssl rand -base64 32 | tr -dc 'A-Za-z0-9' | cut -c1-28)" 'Aa1.'
}

# cert <name> <subject> <subjectAltName>: a key and a certificate signed
# by the root CA in $certs, the key in PKCS#8 as OpenSearch wants it.
# shellcheck disable=SC2154
cert() {
    local name="$1" subject="$2" san="$3"
    openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out "$certs/$name-key.pem" 2>/dev/null
    openssl req -new -key "$certs/$name-key.pem" -subj "$subject" -out "$certs/$name.csr"
    printf 'basicConstraints=CA:FALSE\nkeyUsage=digitalSignature,keyEncipherment\nextendedKeyUsage=serverAuth,clientAuth\n%s\n' \
        "${san:+subjectAltName=$san}" > "$certs/$name.ext"
    openssl x509 -req -in "$certs/$name.csr" -CA "$certs/root-ca.pem" -CAkey "$certs/root-ca-key.pem" -CAcreateserial \
        -days 7 -sha256 -extfile "$certs/$name.ext" -out "$certs/$name.pem" 2>/dev/null
    rm -f "$certs/$name.csr" "$certs/$name.ext"
}
