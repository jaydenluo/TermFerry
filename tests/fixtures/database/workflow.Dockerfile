FROM docker:29-cli AS docker_cli
FROM ubuntu:24.04
RUN apt-get update && apt-get install -y --no-install-recommends openssh-server iproute2 ca-certificates \
    && mkdir -p /run/sshd && rm -rf /var/lib/apt/lists/*
COPY --from=docker_cli /usr/local/bin/docker /usr/local/bin/docker
COPY start-sshd.sh /start-sshd.sh
ENTRYPOINT ["sh", "/start-sshd.sh"]
