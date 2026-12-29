class LegacyBooking < ApplicationRecord
  self.table_name = "legacy_bookings"
  self.primary_key = "awb"
end
