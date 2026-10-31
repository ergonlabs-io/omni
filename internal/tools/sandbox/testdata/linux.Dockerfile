# What `make test-sandbox-linux` and `make test-linux` run in. Tools only: the source comes in as a
# read-only mount when the container starts, and it has no network and no
# credentials of any kind.
FROM golang:1.26
RUN apt-get update \
	&& apt-get install -y --no-install-recommends bubblewrap git procps ripgrep \
	&& rm -rf /var/lib/apt/lists/*

# Not root, because users aren't, and root gets past checks they don't.
RUN useradd --create-home tester
USER tester

# The suite makes its own home for each test. This is for anything that goes to
# the real one by mistake: there is nothing there worth finding.
RUN mkdir -p ~/.ssh ~/.aws \
	&& echo "fake key" > ~/.ssh/id_ed25519 \
	&& printf '[default]\naws_secret_access_key = fake\n' > ~/.aws/credentials \
	&& chmod -R go-rwx ~/.ssh ~/.aws
