# Policy adapter for Shelfarr v2026.11.16.1.
# Loaded by Rails from a read-only Compose config.
module MediaStackBookSources
  def approved_torrent_indexers
    approved = ENV.fetch("MEDIA_STACK_APPROVED_BOOK_SOURCES").split(",")
    indexers.select do |indexer|
      approved.include?(indexer["definitionName"]) &&
        indexer["protocol"] == "torrent" && indexer["privacy"] == "public" &&
        indexer["enable"] == true && indexer["supportsSearch"] == true &&
        indexer["id"].to_i.positive?
    end
  end

  private

  def execute_search(query, type:, categories:, limit:, indexer_ids:)
    allowed = approved_torrent_indexers.map { |indexer| indexer.fetch("id") }
    allowed &= indexer_ids if indexer_ids
    return [] if allowed.empty?

    super(query, type: type, categories: categories, limit: limit, indexer_ids: allowed)
      .select { |result| allowed.include?(result["indexerId"]) }
  end
end

module MediaStackBookSelection
  private

  def find_matching_results
    eligible = super.select do |result|
      result.source == "prowlarr" && result.download_type == "torrent" &&
        result.downloadable? && meets_seeder_threshold?(result)
    end
    # Different eligible releases may be different editions or narrators.
    # Shelfarr turns a failed automatic selection into operator review.
    eligible.size == 1 ? eligible : []
  end
end

module MediaStackBookDispatch
  def perform(download_id)
    download = Download.find_by(id: download_id)
    return super unless download&.queued?

    result = download.search_result || download.request.search_results.selected.first
    if result&.source == "prowlarr" && result.download_type == "torrent" &&
        IndexerClients::Prowlarr.approved_torrent_indexers.any? { |indexer| indexer["id"] == result.indexer_id }
      return super
    end

    download.update!(status: :failed)
    download.request.mark_for_attention!("Book acquisition requires an approved Prowlarr torrent.")
  end
end

module MediaStackBookClient
  def reachable?(client)
    return false unless client.name == "Media Stack Books" &&
      client.client_type == "qbittorrent" &&
      client.url == ENV.fetch("MEDIA_STACK_BOOK_CLIENT_URL") &&
      client.category == "books" && client.download_path == "/data/torrents/books"

    super
  end
end

module MediaStackCustomBookProviders
  def enabled
    none
  end
end

Rails.application.config.to_prepare do
  IndexerClients::Prowlarr.singleton_class.prepend(MediaStackBookSources)
  AutoSelectService.prepend(MediaStackBookSelection)
  DownloadJob.prepend(MediaStackBookDispatch)
  DownloadClientSelector.singleton_class.prepend(MediaStackBookClient)
  AcquisitionProvider.singleton_class.prepend(MediaStackCustomBookProviders)
end
