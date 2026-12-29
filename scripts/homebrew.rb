# frozen_string_literal: true

require "digest"
require "fileutils"
require "json"
require "pathname"
require "rubygems/package"
require "tempfile"

# Stage the exact build in a Homebrew keg. Switching uses the linked keg
# instead of opt, which brew install --skip-link can move independently.
module AgentaHomebrew
  TAP = "tenfyzhong/tap"
  FORMULA = "#{TAP}/agenta"

  def self.snapshot(binary, cache)
    previous = ENV["SOURCE_DATE_EPOCH"]
    abort "Missing local executable: #{binary}" unless File.file?(binary) && File.executable?(binary)

    directory = File.join(cache, "agenta-local-artifacts")
    FileUtils.mkdir_p(directory)
    ENV["SOURCE_DATE_EPOCH"] = "0"
    Tempfile.create(["agenta-", ".tar.gz"], directory) do |archive|
      Tempfile.create(["agenta-", ".tar"], directory) do |tarfile|
        Gem::Package::TarWriter.new(tarfile) do |tar|
          tar.add_file_simple("agenta", 0o755, File.size(binary)) do |entry|
            File.open(binary, "rb") { |input| IO.copy_stream(input, entry) }
          end
        end
        tarfile.flush
        abort "Could not compress the local build" unless system("gzip", "-n", "-c", tarfile.path, out: archive)
      end
      archive.flush
      digest = Digest::SHA256.file(archive.path).hexdigest
      path = File.join(directory, "#{digest}.tar.gz")
      File.rename(archive.path, path)
      path
    end
  ensure
    ENV["SOURCE_DATE_EPOCH"] = previous
  end

  def self.channel(keg)
    return "head" if keg.version.head?
    return "local" if (Pathname(keg.to_path)/"share/agenta/agenta-local.json").file?

    "stable"
  end

  def self.order(keg, mode)
    return keg.scheme_and_version if mode == "stable"
    return [keg.tab.source_modified_time.to_i, keg.version.revision] if mode == "head"

    [keg.tab.time.to_i, Pathname(keg.to_path).mtime.to_f]
  end

  def self.select_keg(kegs, mode)
    kegs.select { |keg| channel(keg) == mode }.max_by { |keg| order(keg, mode) } ||
      abort("Agenta #{mode} is not installed. Run make update VERSION=#{mode}")
  end

  def self.installed
    rack = HOMEBREW_CELLAR/"agenta"
    return [] unless rack.directory?

    rack.subdirs.map { |dir| Keg.new(dir) }.select { |keg| keg.tab.tap&.name == TAP }
  end

  def self.link(keg)
    ref = HOMEBREW_LINKED_KEGS/"agenta"
    previous = Keg.new(ref.realpath) if ref.symlink?
    return if previous && previous.to_path == keg.to_path && keg.optlinked?
    abort "Agenta is linked from another tap" if previous && previous.tab.tap&.name != TAP

    Homebrew::Unlink.unlink(previous) if previous
    begin
      keg.lock { keg.link }
    rescue StandardError
      previous.lock { previous.link } if previous && !ref.symlink?
      raise
    end
  end

  def self.verify_local(keg, digest)
    manifest = keg/"share/agenta/agenta-local.json"
    abort "Homebrew did not stage the selected build" unless manifest.file? && JSON.parse(manifest.read)["sha256"] == digest

    # The reproducible archive uses epoch timestamps. The daemon checks the
    # executable's mtime to detect a newer installation of a local build.
    binary = keg/"bin/agenta"
    FileUtils.touch(binary, mtime: manifest.mtime) if binary.mtime.to_i.zero?
  end

  def self.run(action, mode, binary)
    require "keg"
    require "unlink"
    abort "Invalid action" unless %w[install update switch].include?(action)
    abort "Invalid version" unless %w[local stable head].include?(mode)
    return link(select_keg(installed, mode)) if action == "switch"

    args = ["install", "--skip-link"]
    ENV.delete("HOMEBREW_AGENTA_LOCAL_ARCHIVE")
    if mode == "local"
      path = snapshot(binary, HOMEBREW_CACHE)
      digest = File.basename(path, ".tar.gz")
      version = "0.0.0-local.#{digest[0, 12]}"
      ENV["HOMEBREW_AGENTA_LOCAL_ARCHIVE"] = path
      ENV["HOMEBREW_NO_AUTO_UPDATE"] = "1"
      args << "--build-from-source"
    elsif mode == "head"
      args << "--HEAD"
      args << "--fetch-HEAD" if action == "update"
    end

    unless version && installed.any? { |keg| keg.version.to_s == version }
      abort "Homebrew installation failed" unless system(HOMEBREW_BREW_FILE.to_s, *args, FORMULA)
    end
    candidates = installed
    if version
      candidates = candidates.select { |keg| keg.version.to_s == version }
      verify_local(HOMEBREW_CELLAR/"agenta"/version, digest)
    end
    link(select_keg(candidates, mode))
  end
end

AgentaHomebrew.run(*ARGV) if $PROGRAM_NAME == __FILE__
