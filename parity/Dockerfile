# Throwaway environment for the parity harness. Every implementation runs in
# exactly this image, as root, with the sandbox at real paths. parity/run.sh
# builds it from a context holding this file, requirements-harness.txt (the
# harness's own PyYAML) and, only while the Python implementation is in the
# tree, its requirements.txt.
FROM python:3.14-slim@sha256:f57c4c23b985d95deea5bc5249e2f9c8a512b4cc9d5d3fd31900cbd2f5f0a604
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      rsync acl attr openssl ca-certificates tzdata util-linux \
 && rm -rf /var/lib/apt/lists/*
COPY requirements*.txt /tmp/requirements/
RUN if [ -f /tmp/requirements/requirements.txt ]; then \
      pip install --no-cache-dir --require-hashes -r /tmp/requirements/requirements.txt; \
    else \
      pip install --no-cache-dir --require-hashes -r /tmp/requirements/requirements-harness.txt; \
    fi \
 && rm -rf /tmp/requirements
# Fixed unprivileged account for run_as actions (with one supplementary
# group, so a missing setgroups() call is visible in the action log).
RUN groupadd --gid 1500 parity && groupadd --gid 1501 paritysup \
 && useradd --uid 1500 --gid 1500 --groups paritysup --home-dir /home/parity \
      --create-home --shell /bin/sh parity
# Fixed, non-UTC zone without DST, so local-vs-UTC mix-ups are visible.
RUN ln -sf /usr/share/zoneinfo/Asia/Taipei /etc/localtime \
 && echo Asia/Taipei > /etc/timezone
