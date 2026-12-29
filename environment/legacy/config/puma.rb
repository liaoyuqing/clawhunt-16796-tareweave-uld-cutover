workers 0
threads 1, 8
port ENV.fetch("PORT", 8000)
environment ENV.fetch("RAILS_ENV", "production")
preload_app!
