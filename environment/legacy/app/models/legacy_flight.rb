class LegacyFlight < ApplicationRecord
  self.table_name = "legacy_flights"
  self.primary_key = "flight_id"
end
