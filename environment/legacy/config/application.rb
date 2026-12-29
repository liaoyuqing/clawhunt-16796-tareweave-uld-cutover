require_relative "boot"

require "rails"
require "active_model/railtie"
require "active_record/railtie"
require "action_controller/railtie"

Bundler.require(*Rails.groups)

module LegacyCargo
  class Application < Rails::Application
    config.load_defaults 7.1
    config.api_only = true
    config.eager_load = true
    config.log_level = :warn
    config.secret_key_base = ENV.fetch("SECRET_KEY_BASE", "synthetic-legacy-cargo-signing-material-00000000000000000000000000000000")
    config.hosts.clear
    config.active_record.default_timezone = :utc
    config.active_record.time_zone_aware_attributes = false
  end
end
