# syntax=docker/dockerfile:1
FROM ruby:3.2-bookworm@sha256:bf13a46a498fb4055d0e52495c351a2648c8bc8d41b473ee3f734041a74c7f56

RUN sed -i 's|http://deb.debian.org|https://mirrors.aliyun.com|g; s|http://security.debian.org|https://mirrors.aliyun.com|g' /etc/apt/sources.list.d/debian.sources \
    && apt-get update \
    && apt-get install -y --no-install-recommends build-essential default-libmysqlclient-dev ca-certificates \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /app
ENV RAILS_ENV=production BUNDLE_WITHOUT=development:test
COPY legacy/Gemfile legacy/Gemfile.lock ./
RUN bundle config set --global mirror.https://rubygems.org https://mirrors.aliyun.com/rubygems/ \
    && bundle install --jobs 4 --retry 3
COPY legacy/ /app/
EXPOSE 8000
CMD ["bundle", "exec", "puma", "-b", "tcp://0.0.0.0:8000", "-e", "production", "config.ru"]
