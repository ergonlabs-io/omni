# Static bubblewrap and ripgrep, for copying into any task's image. A task's image
# may have neither, and has no network to fetch them with.
FROM alpine:3.20 AS build
RUN apk add --no-cache build-base meson libcap-dev libcap-static linux-headers curl xz tar
WORKDIR /src
RUN curl -fsSLO https://github.com/containers/bubblewrap/releases/download/v0.13.1/bubblewrap-0.13.1.tar.xz \
	&& echo "0e85c8702248b8dd64144f594147553650cdd0e4c951690345faace79c217c4d  bubblewrap-0.13.1.tar.xz" | sha256sum -c - \
	&& tar -xf bubblewrap-0.13.1.tar.xz \
	&& cd bubblewrap-0.13.1 \
	&& LDFLAGS=-static meson setup build -Dprefer_static=true -Dselinux=disabled -Dman=disabled -Dtests=false \
		-Dbash_completion=disabled -Dzsh_completion=disabled \
	&& meson compile -C build bwrap \
	&& install -m 0755 build/bwrap /bwrap
RUN case "$(uname -m)" in \
	aarch64) a=aarch64-unknown-linux-musl; s=800b1e7206afe799dfb5a6901f23147cfaabe0e52210538100f61e86e1740915 ;; \
	x86_64) a=x86_64-unknown-linux-musl; s=33e15bcf1624b25cdd2a55813a47a2f95dbe126268203e76aa6a585d1e7b149c ;; \
	esac \
	&& curl -fsSLO "https://github.com/BurntSushi/ripgrep/releases/download/15.2.0/ripgrep-15.2.0-$a.tar.gz" \
	&& echo "$s  ripgrep-15.2.0-$a.tar.gz" | sha256sum -c - \
	&& tar -xzf "ripgrep-15.2.0-$a.tar.gz" --strip-components=1 "ripgrep-15.2.0-$a/rg" \
	&& install -m 0755 rg /rg

FROM scratch
COPY --from=build /bwrap /rg /
