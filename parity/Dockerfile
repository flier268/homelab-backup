# Throwaway environment for the parity harness. Both implementations run in
# exactly this image, as root, with the sandbox at real paths. Build context
# is the repository root (requirements.txt is needed).
FROM python:3.12-slim@sha256:5b5fe805d367f8f5a359ded6ab2652b7f9a206453ee6ee789c0045ba6ec15016
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      rsync acl attr openssl ca-certificates tzdata util-linux \
 && rm -rf /var/lib/apt/lists/*
COPY requirements.txt /tmp/requirements.txt
RUN pip install --no-cache-dir --require-hashes -r /tmp/requirements.txt \
 && rm /tmp/requirements.txt
# Fixed unprivileged account for run_as actions (with one supplementary
# group, so a missing setgroups() call is visible in the action log).
RUN groupadd --gid 1500 parity && groupadd --gid 1501 paritysup \
 && useradd --uid 1500 --gid 1500 --groups paritysup --home-dir /home/parity \
      --create-home --shell /bin/sh parity
# Fixed, non-UTC zone without DST, so local-vs-UTC mix-ups are visible.
RUN ln -sf /usr/share/zoneinfo/Asia/Taipei /etc/localtime \
 && echo Asia/Taipei > /etc/timezone
