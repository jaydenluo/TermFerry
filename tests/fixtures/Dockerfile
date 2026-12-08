FROM ubuntu:24.04
RUN apt-get update && apt-get install -y --no-install-recommends \
    openssh-server openssh-client sudo ca-certificates \
    && rm -rf /var/lib/apt/lists/*
RUN mkdir -p /var/run/sshd /etc/ssh/sshd_config.d /root/.ssh
COPY sshd_config /etc/ssh/sshd_config
RUN chmod 600 /root/.ssh 2>/dev/null || true
RUN printf 'root:TestPass123!\n' | chpasswd
RUN sed -i 's/#PermitRootLogin.*/PermitRootLogin yes/' /etc/ssh/sshd_config
EXPOSE 22
CMD ["/usr/sbin/sshd", "-D", "-e"]
