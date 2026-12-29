require "rubygems"
Gem::Specification.to_a.sort_by { |s| [s.name, s.version.to_s] }.each do |s|
  dir = s.full_gem_path.to_s
  pats = ["LICENSE*", "LICENCE*", "COPYING*", "MIT-LICENSE*", "License*", "*.gemspec"]
  files = pats.flat_map { |p| Dir.glob(File.join(dir, p)) }.uniq.map { |f| f.sub(dir + "/", "") }
  puts [s.name, s.version.to_s, s.licenses.join(";"), s.homepage.to_s, dir, files.join(";")].join("|")
end
