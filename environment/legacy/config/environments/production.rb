Rails.application.configure do
  config.eager_load = true
  config.log_level = :warn
  config.consider_all_requests_local = false
  config.secret_key_base = ENV.fetch("SECRET_KEY_BASE", "synthetic-legacy-cargo-signing-material-00000000000000000000000000000000")
  config.hosts.clear
end
