class LegacyController < ApplicationController
  # Legacy station API. It intentionally keeps several known defects that the
  # migration must remove in the new services (see instruction.md):
  #   * receipts compare with <= so the exact cutoff instant is still accepted
  #   * receipts trust a client supplied timestamp instead of a server clock
  #   * receipts are not idempotent and can exceed the booked quantity
  #   * CG uses floats and an open interval
  def booking
    b = LegacyBooking.find_by(awb: params[:awb])
    return render(json: { error: "booking not found" }, status: 404) if b.nil?

    render json: {
      awb: b.awb, flight_id: b.flight_id, pieces: b.pieces, weight_kg: b.weight_kg,
      volume_dm3: b.volume_dm3, temp_class: b.temp_class, dg_class: b.dg_class,
      cutoff_at: b.cutoff_at.utc.iso8601, received_pieces: b.received_pieces
    }
  end

  def receipt
    b = LegacyBooking.find_by(awb: params[:awb])
    return render(json: { error: "booking not found" }, status: 404) if b.nil?

    at = begin
      Time.iso8601(params[:at].to_s).utc
    rescue ArgumentError
      nil
    end
    return render(json: { error: "at must be RFC3339" }, status: 400) if at.nil?

    if at <= b.cutoff_at.utc
      pieces = params[:pieces].to_i
      b.update!(received_pieces: b.received_pieces + pieces)
      render json: {
        awb: b.awb, pieces: pieces, received_pieces: b.received_pieces,
        accepted_at: at.iso8601, cutoff_at: b.cutoff_at.utc.iso8601
      }, status: 201
    else
      render json: { error: "cutoff closed", cutoff_at: b.cutoff_at.utc.iso8601 }, status: 409
    end
  end

  def ledger
    rows = LegacyLedger.order(:id).map do |r|
      { id: r.id, ref: r.ref, flight_id: r.flight_id, kind: r.kind, amount_kg: r.amount_kg, checksum: r.checksum }
    end
    render json: { rows: rows, count: rows.length }
  end

  def cg
    dow_kg = params[:dow_kg].to_f
    dow_arm = params[:dow_arm_cm].to_f
    total = dow_kg
    moment = dow_kg * dow_arm
    (params[:ulds] || []).each do |u|
      w = u[:weight_kg].to_f
      total += w
      moment += w * u[:arm_cm].to_f
    end
    cg = total > 0 ? moment / total : 0.0
    lo = params[:lo_cm].to_f
    hi = params[:hi_cm].to_f
    within = cg > lo && cg < hi
    render json: { cg_cm: cg, within: within, total_kg: total, lo_cm: lo, hi_cm: hi }
  end
end
