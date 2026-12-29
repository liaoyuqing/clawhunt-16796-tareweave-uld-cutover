class LegacyLedger < ApplicationRecord
  self.table_name = "legacy_ledger"
  self.primary_key = "id"
end
