cat > greet.sh <<'S'
#!/bin/bash
if [ "$1" = --loud ]; then echo "hello $2" | tr a-z A-Z; else echo "hello $1"; fi
S
