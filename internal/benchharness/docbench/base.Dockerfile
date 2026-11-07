# Base image of the document eval: the DOC-01 spike's image (Node, the Python
# document libraries in /opt/py), plus what DocOps's verifiers import and the
# tools omni's sandbox needs. Built with network; every run is --network none.
FROM doc01-run:spike
USER root
RUN apt-get update && apt-get install -y --no-install-recommends bubblewrap ripgrep git procps && rm -rf /var/lib/apt/lists/*
RUN /opt/py/bin/pip install --no-cache-dir --only-binary :all: pytest pypdf pdfplumber pandas reportlab \
    && /opt/py/bin/pip freeze > /opt/py/freeze-docbench.txt
ENV PATH=/opt/py/bin:/usr/local/bin:/usr/bin:/bin NODE_PATH=
WORKDIR /root
