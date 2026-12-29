Rails.application.routes.draw do
  get "/healthz", to: "health#show"
  get "/legacy/bookings/:awb", to: "legacy#booking"
  post "/legacy/receipts", to: "legacy#receipt"
  get "/legacy/ledger", to: "legacy#ledger"
  post "/legacy/cg", to: "legacy#cg"
end
