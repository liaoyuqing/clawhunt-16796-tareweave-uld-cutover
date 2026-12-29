class HealthController < ApplicationController
  def show
    render json: { ok: true, service: "legacy-cargo", synthetic: true }
  end
end
