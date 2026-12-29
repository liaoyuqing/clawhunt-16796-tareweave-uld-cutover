# syntax=docker/dockerfile:1
FROM python:3.11-slim@sha256:460ebf263e489b10d56154d7e3f4380623a3dbbb28c1c71d49a0a9766864801d

WORKDIR /tests
COPY wheels /wheels
COPY requirements.txt /requirements.txt
RUN pip install --no-cache-dir --no-index --find-links=/wheels -r /requirements.txt

USER 10002:10002
CMD ["python3", "/tests/grade.py"]
