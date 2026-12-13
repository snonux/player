import '../widgets/music_presence_panel.dart';
import '../l10n/music_localizations.dart';
import '../providers/navigation_preferences_provider.dart';
import '../widgets/navigation_settings.dart';
import '../widgets/music_mini_player.dart';
import '../widgets/music_queue_sheet.dart';
import 'package:cached_network_image/cached_network_image.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';

import '../app_routes.dart';
import '../api/dio_client.dart';
import '../models/models.dart';
import '../providers/api_client_provider.dart';
import '../library_navigation.dart';
import '../widgets/authenticated_network_image.dart';
import '../widgets/global_sync_status.dart';
import '../widgets/library_navigation_drawer.dart';
import '../widgets/network_svg_image.dart';
import '../widgets/server_switch_button.dart';
import '../widgets/thumbnail_zoom.dart';
import '../widgets/state_views.dart';
import '../utils/error_mappers.dart';

/// HTTP header map type used to authenticate cover-image requests against the
/// session-cookie-protected `/api/v1/sets/{id}/cover` endpoint.  Aliased so the
/// intent reads clearly at every call site.
typedef _CoverHeaders = Map<String, String>;

/// Home screen: displays all media sets as a scrollable grid.
///
/// Each card shows the set's cover thumbnail and name.  Tapping a card navigates
/// to [MediaGridScreen] for that set.
///
/// Design notes:
///   - [ConsumerStatefulWidget] is used so we can manage local loading and
///     error state, guard async continuations on [mounted], and call
///     [setState] to trigger rebuilds.
///   - [listSets] is called from [initState] and again on pull-to-refresh.
///     The result is stored locally rather than in a Riverpod provider because
///     this screen owns the full lifecycle (loading → data → refresh).
///   - Error handling distinguishes network/connectivity errors from server
///     errors using top-level helper functions (not instance methods), keeping
///     the error-mapping logic testable and decoupled from the widget.
class SetsListScreen extends ConsumerStatefulWidget {
  const SetsListScreen({super.key, this.initialCollection});
  final ValueNotifier<MusicCollection?>? initialCollection;

  @override
  ConsumerState<SetsListScreen> createState() => _SetsListScreenState();
}

class _SetsListScreenState extends ConsumerState<SetsListScreen> {
  bool _landingOpened = false;
  void _openInitialCollection() {
    final collection = widget.initialCollection?.value;
    if (_landingOpened ||
        collection == null ||
        collection == MusicCollection.library) {
      return;
    }
    _landingOpened = true;
    widget.initialCollection?.value = null;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted && GoRouterState.of(context).uri.path == AppRoutes.home) {
        context.push(collection.route);
      }
    });
    // A router refresh can leave its equal route configuration untouched, so
    // there may be no frame scheduled to deliver this one-shot handoff.
    WidgetsBinding.instance.scheduleFrame();
  }

  @override
  void didUpdateWidget(covariant SetsListScreen oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.initialCollection != widget.initialCollection) {
      oldWidget.initialCollection?.removeListener(_openInitialCollection);
      widget.initialCollection?.addListener(_openInitialCollection);
    }
    _openInitialCollection();
  }

  // Nullable: null means "not yet loaded" (loading indicator is shown).
  List<MediaSet>? _sets;

  // The library grid lists visible sets. Hidden sets open in this same grid.
  bool _showingHidden = false;

  // Non-null when the last load attempt failed.
  String? _error;

  // True while the initial or refresh load is in flight.
  bool _isLoading = false;

  // Headers used to authenticate cover-image requests. Computed once from the
  // secure bearer store and cookie jar after the first frame; an empty map is a safe default
  // because CachedNetworkImage simply omits the header and the server will
  // respond 401 — falling back to the placeholder via [_CoverImage]'s
  // errorWidget.  Stored on the state (not rebuilt per frame) so the cookie
  // is read once per screen lifecycle.
  _CoverHeaders _coverHeaders = const {};

  @override
  void initState() {
    super.initState();
    widget.initialCollection?.addListener(_openInitialCollection);
    _openInitialCollection();
    // Defer the first load until after the first frame so [ref] is fully bound
    // and any provider overrides in the test environment are applied.
    WidgetsBinding.instance.addPostFrameCallback((_) async {
      await _loadCoverHeaders();
      if (mounted) await _load();
    });
  }

  @override
  void dispose() {
    widget.initialCollection?.removeListener(_openInitialCollection);
    super.dispose();
  }

  // ---------------------------------------------------------------------------
  // Data loading
  // ---------------------------------------------------------------------------

  /// Fetches all sets from the server and updates local state.
  ///
  /// Called on first mount and on pull-to-refresh.  Errors are mapped by the
  /// top-level [setsErrorMessage] helper so the widget itself stays simple.
  Future<void> _load() async {
    if (!mounted) return;
    setState(() {
      _isLoading = true;
      _error = null;
    });

    try {
      final client = ref.read(apiClientProvider);
      final sets = await client.listSets();
      if (!mounted) return;
      setState(() {
        _sets = sets;
        _isLoading = false;
      });
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _error = setsErrorMessage(e);
        _isLoading = false;
      });
    }
  }

  int get _hiddenCount => _sets?.where((set) => set.hidden).length ?? 0;

  /// Writes the account preference and updates the card in place.
  ///
  /// Showing the last hidden set returns to the library, where that set
  /// belongs again. The open set itself is unchanged; this only filters lists.
  Future<void> _toggleHidden(MediaSet set) async {
    try {
      final hidden =
          await ref.read(apiClientProvider).setSetHidden(set.id, !set.hidden);
      if (!mounted) return;
      setState(() {
        _sets = [
          for (final item in _sets ?? <MediaSet>[])
            if (item.id == set.id) item.withHidden(hidden) else item,
        ];
        if (_showingHidden && _hiddenCount == 0) _showingHidden = false;
      });
    } catch (e) {
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text(setsErrorMessage(e))),
      );
    }
  }

  /// Reads the bearer token and current session cookie for cover requests.
  ///
  /// CachedNetworkImage bypasses Dio (it uses its own http.Client), so the
  /// credentials that Dio normally attaches must be replayed manually via
  /// [CachedNetworkImage.httpHeaders] — mirroring the pattern in
  /// [audio_player_screen.dart] and [video_player_screen.dart].
  Future<void> _loadCoverHeaders() async {
    final storage = ref.read(tokenStorageProvider);
    final jar = ref.read(cookieJarProvider);
    final uri = ref.read(playerBaseUrlProvider);
    final headers = await accountRequestHeaders(
      uri: uri,
      baseUrl: ref.read(playerBaseUrlProvider),
      storage: storage,
      cookieJar: jar,
      mutations: ref.read(credentialMutationQueueProvider),
    );
    if (!mounted) return;
    setState(() {
      _coverHeaders = headers;
    });
  }

  // ---------------------------------------------------------------------------
  // Build
  // ---------------------------------------------------------------------------

  @override
  Widget build(BuildContext context) {
    final hiddenMusicSections =
        ref.watch(navigationPreferencesProvider).valueOrNull?.hidden ??
            const <MusicCollection>{};
    return PopScope(
      canPop: !_showingHidden,
      onPopInvokedWithResult: (didPop, _) {
        if (!didPop && _showingHidden) {
          setState(() => _showingHidden = false);
        }
      },
      child: Scaffold(
        bottomNavigationBar: const MusicMiniPlayer(),
        appBar: _buildAppBar(context),
        drawer: LibraryNavigationDrawer(
          extras: [
            const DrawerDestination(
                icon: Icons.radio, label: 'Web radio', route: AppRoutes.radio),
            const DrawerDestination(
                icon: Icons.history,
                label: 'Continue Watching',
                route: AppRoutes.continueWatching),
            if (_hiddenCount > 0)
              DrawerDestination(
                key: const Key('hidden_sets_drawer'),
                icon: Icons.visibility_off_outlined,
                label: 'Hidden sets',
                route: AppRoutes.home,
                selected: _showingHidden,
                onTap: () => setState(() => _showingHidden = true),
              ),
          ],
          children: [
            DrawerSectionLabel(context.tr('Music')),
            for (final section in MusicCollection.values.skip(1))
              if (!hiddenMusicSections.contains(section))
                DrawerDestination(
                    icon: switch (section) {
                      MusicCollection.albums => Icons.album_outlined,
                      MusicCollection.artists => Icons.people_outline,
                      _ => Icons.library_music,
                    },
                    label: context.tr(section.label),
                    route: section.route),
            // Hidden shortcuts stay reachable in one place.
            if (hiddenMusicSections.isNotEmpty)
              const Padding(
                  padding: EdgeInsets.symmetric(horizontal: 28),
                  child: AllMusicViews(closeDrawer: true)),
            const Padding(
              padding: EdgeInsets.symmetric(horizontal: 28, vertical: 8),
              child: Divider(height: 1),
            ),
            DrawerDestination(
                key: const Key('server_switch_to_local'),
                icon: Icons.phone_android,
                label: 'On this device',
                route: AppRoutes.localLibrary,
                onTap: () => switchToLocalLibrary(ref, context)),
            const DrawerDestination(
                icon: Icons.share_outlined,
                label: 'My Shares',
                route: AppRoutes.shares),
            DrawerDestination(
                key: const Key('home_settings_button'),
                icon: Icons.settings_outlined,
                label: context.tr('Settings'),
                route: AppRoutes.settings),
            const Padding(
                padding: EdgeInsets.symmetric(horizontal: 12),
                child: GlobalSyncMenuTile()),
            DrawerSectionLabel(context.tr('View')),
            const Padding(
                padding: EdgeInsets.symmetric(horizontal: 12),
                child: PreviewSizeMenuItems()),
          ],
        ),
        body: Column(children: [
          ConstrainedBox(
            constraints: const BoxConstraints(maxHeight: 320),
            child: SingleChildScrollView(
              child: MusicPresencePanel(
                  key: ObjectKey(ref.watch(apiClientProvider))),
            ),
          ),
          Expanded(child: _buildBody(context)),
        ]),
      ),
    );
  }

  /// Builds the app bar with the server switch and Settings actions.
  ///
  /// Hidden sets replace the drawer button with Back so the library is one
  /// step away. The drawer entry is how that view is opened.
  AppBar _buildAppBar(BuildContext context) {
    return AppBar(
      title: Text(_showingHidden ? 'Hidden sets' : context.tr('Library')),
      leading: _showingHidden
          ? BackButton(onPressed: () => setState(() => _showingHidden = false))
          : null,
      actions: const [MusicQueueButton(), ServerSwitchButton()],
    );
  }

  /// Builds the main body, delegating to the appropriate state widget:
  ///   - Loading spinner (first load, before any data arrives).
  ///   - Error view with a retry button.
  ///   - Empty-state message when the server returns an empty list.
  ///   - Grid of set cards once data is available.
  Widget _buildBody(BuildContext context) {
    // Show a full-screen spinner only on the very first load (no data yet).
    if (_isLoading && _sets == null) {
      return const Center(
        key: Key('sets_loading'),
        child: CircularProgressIndicator(),
      );
    }

    // Show an error view with a retry button if the load failed.
    if (_error != null) {
      return ErrorRetryView(
        keyPrefix: 'sets',
        message: _error!,
        onRetry: _load,
      );
    }

    // [RefreshIndicator] wraps the scrollable content so pull-to-refresh
    // triggers [_load] on both the grid and the empty-state view.
    return RefreshIndicator(
      onRefresh: _load,
      child: _libraryContent(),
    );
  }

  /// Visible sets on the library, or hidden sets when that view is open.
  Widget _libraryContent() {
    final sets = _sets;
    if (sets == null || sets.isEmpty) {
      return const EmptyStateView(
          icon: Icons.video_library_outlined,
          title: 'No sets found',
          titleKey: Key('sets_empty'),
          message: 'Pull down to refresh.');
    }
    final displayed =
        sets.where((set) => set.hidden == _showingHidden).toList();
    if (displayed.isEmpty) return _emptyFilteredSets();
    return _SetsGrid(
      sets: displayed,
      coverHeaders: _coverHeaders,
      onToggleHidden: _toggleHidden,
    );
  }

  Widget _emptyFilteredSets() {
    if (_showingHidden) {
      return const EmptyStateView(
          icon: Icons.visibility_off_outlined,
          title: 'No hidden sets',
          titleKey: Key('hidden_sets_empty'),
          message:
              'Sets you hide leave the library until you show them again.');
    }
    return const EmptyStateView(
        icon: Icons.visibility_off_outlined,
        title: 'All sets are hidden',
        titleKey: Key('sets_all_hidden'),
        message: 'Open Hidden sets in the menu to show one again.');
  }
}

// ---------------------------------------------------------------------------
// Sub-widgets
// ---------------------------------------------------------------------------

/// Scrollable grid of [MediaSet] cards.
///
/// Extracted into its own stateless widget so [_SetsListScreenState] stays
/// below 50 lines and the grid layout is independently testable.
///
/// [coverHeaders] are forwarded to each [_CoverImage] so the session cookie
/// is attached to the underlying `/api/v1/sets/{id}/cover` request.  Passing
/// the headers through the tree avoids reading [ref] inside every card.
class _SetsGrid extends ConsumerWidget {
  const _SetsGrid({
    required this.sets,
    required this.coverHeaders,
    required this.onToggleHidden,
  });

  final List<MediaSet> sets;
  final _CoverHeaders coverHeaders;
  final Future<void> Function(MediaSet set) onToggleHidden;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    // Build the cover-URL lookup once per grid build so each card does not
    // need its own ref read (DRY) and so this stays testable: tests override
    // [apiClientProvider] with a fake whose [setFolderCoverUrl] returns a
    // stable string they can assert against.
    final client = ref.watch(apiClientProvider);
    String coverUrlFor(int setId) => client.setFolderCoverUrl(setId);

    return ThumbnailZoom(
        builder: (context, scale) => LayoutBuilder(
            builder: (context, constraints) => GridView.builder(
                  key: const Key('sets_grid'),
                  physics: const AlwaysScrollableScrollPhysics(),
                  padding: const EdgeInsets.all(12),
                  gridDelegate: SliverGridDelegateWithFixedCrossAxisCount(
                    crossAxisCount:
                        thumbnailColumns(constraints.maxWidth, scale),
                    crossAxisSpacing: 12,
                    mainAxisSpacing: 12,
                    // Slightly taller than square to accommodate the title row below.
                    childAspectRatio: 0.85,
                  ),
                  itemCount: sets.length,
                  itemBuilder: (context, index) {
                    final mediaSet = sets[index];
                    return _SetCard(
                      mediaSet: mediaSet,
                      coverUrl: coverUrlFor(mediaSet.id),
                      coverHeaders: coverHeaders,
                      onToggleHidden: () => onToggleHidden(mediaSet),
                    );
                  },
                )));
  }
}

/// Material 3 card representing a single [MediaSet].
///
/// Shows: cover thumbnail (with placeholder and error fallback) and set name.
///
/// Tapping navigates to [AppRoutes.mediaGridPath] for the set.
class _SetCard extends StatelessWidget {
  const _SetCard({
    required this.mediaSet,
    required this.coverUrl,
    required this.coverHeaders,
    required this.onToggleHidden,
  });

  final MediaSet mediaSet;
  final VoidCallback onToggleHidden;

  /// Absolute URL of the cover endpoint for this set
  /// (`<base>/api/v1/sets/{id}/cover`).
  final String coverUrl;

  /// Headers attached to the cover request (session cookie).
  final _CoverHeaders coverHeaders;

  @override
  Widget build(BuildContext context) {
    return Card(
      key: Key('set_card_${mediaSet.id}'),
      clipBehavior: Clip.antiAlias,
      child: InkWell(
        // Pass the set name as a route extra so MediaGridScreen can show it in
        // the app bar immediately, without making a second API call.
        onTap: () => context.push(
          AppRoutes.mediaGridPath(mediaSet.id),
          extra: mediaSet.name,
        ),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            // Cover thumbnail: takes up ~70 % of the card height.
            Expanded(
              child: _CoverImage(
                mediaSet: mediaSet,
                coverUrl: coverUrl,
                coverHeaders: coverHeaders,
              ),
            ),
            // Name row. The menu is outside the open tap so Hide / Show
            // does not also open the set.
            _NameRow(mediaSet: mediaSet, onToggleHidden: onToggleHidden),
          ],
        ),
      ),
    );
  }
}

/// Displays the set's cover image via [CachedNetworkImage].
///
/// Unlike the previous implementation, this widget never inspects
/// [MediaSet.coverThumbnailPath] (which is always empty in the listSets
/// response).  Instead it unconditionally requests `GET /api/v1/sets/{id}/cover`
/// and lets the server tell us whether a cover exists: 200 returns the image;
/// 404 triggers [errorWidget] which renders the folder-icon placeholder.
/// The cover is one of the set's thumbnails and may therefore be an SVG;
/// a file the bitmap decoder rejects is retried as SVG with the same headers
/// (see [bitmapErrorOrSvg]) before the placeholder is shown.
/// This keeps the client truthful to the API contract and reuses the same
/// pattern already in [folder_browser_screen.dart] for folder covers.
///
/// The session cookie is forwarded via [CachedNetworkImage.httpHeaders] because
/// CachedNetworkImage bypasses Dio's interceptors and would otherwise hit the
/// 401 path on the session-gated cover endpoint.
class _CoverImage extends ConsumerWidget {
  const _CoverImage({
    required this.mediaSet,
    required this.coverUrl,
    required this.coverHeaders,
  });

  final MediaSet mediaSet;

  /// Absolute URL of the cover endpoint
  /// (`<base>/api/v1/sets/{id}/cover`).
  final String coverUrl;

  /// HTTP headers attached to the cover request. Empty when
  /// no credential is available — the server will return 401 and the
  /// error widget will render the folder placeholder, which is the same
  /// outcome as a missing cover.
  final _CoverHeaders coverHeaders;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final allowedOrigin = ref.read(playerBaseUrlProvider).origin;
    final coverUri = Uri.tryParse(coverUrl);
    final isAllowed = coverUri != null &&
        (coverUri.scheme == 'http' || coverUri.scheme == 'https') &&
        coverUri.origin == allowedOrigin;
    return Stack(
      fit: StackFit.expand,
      children: [
        // Cover thumbnail: always attempt the cover endpoint when a URL is
        // available.  404 / 401 are caught by [errorWidget] which renders the
        // folder placeholder.  An empty URL short-circuits to the placeholder
        // immediately (matches [_FolderCoverImage] in folder_browser_screen.dart
        // and keeps widget tests hermetic when fakes return '').
        if (!isAllowed)
          _placeholderWidget(context)
        else
          CachedNetworkImage(
            imageUrl: coverUrl,
            cacheKey: authenticatedImageCacheKey(coverUrl, coverHeaders),
            httpHeaders: coverHeaders,
            fit: BoxFit.cover,
            placeholder: (_, __) => _loadingWidget(),
            errorWidget: (context, _, error) => bitmapErrorOrSvg(
              context,
              error: error,
              imageUrl: coverUrl,
              headers: coverHeaders,
              fit: BoxFit.cover,
              placeholder: (_, __) => _loadingWidget(),
              errorWidget: (context, _, __) => _placeholderWidget(context),
            ),
          ),
      ],
    );
  }

  // Static helpers: neither uses [this], so they are class-scoped utilities
  // rather than instance methods.
  static Widget _loadingWidget() =>
      const Center(child: CircularProgressIndicator());

  static Widget _placeholderWidget(BuildContext context) => ColoredBox(
        color: Theme.of(context).colorScheme.surfaceContainerHighest,
        child: Icon(
          Icons.folder_outlined,
          size: 48,
          color: Theme.of(context).colorScheme.onSurfaceVariant,
        ),
      );
}

/// Name row below the cover thumbnail.
///
/// Shows the set name in a single line (ellipsis on overflow).
class _NameRow extends StatelessWidget {
  const _NameRow({required this.mediaSet, required this.onToggleHidden});

  final MediaSet mediaSet;
  final VoidCallback onToggleHidden;

  @override
  Widget build(BuildContext context) {
    final show = mediaSet.hidden;
    return Padding(
      padding: const EdgeInsets.only(left: 8),
      child: Row(
        children: [
          Expanded(
            child: Text(
              mediaSet.name,
              style: Theme.of(context).textTheme.bodyMedium?.copyWith(
                    fontWeight: FontWeight.w600,
                  ),
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
            ),
          ),
          PopupMenuButton<String>(
            key: Key('set_menu_${mediaSet.id}'),
            tooltip: 'Set actions',
            padding: const EdgeInsets.all(12),
            iconSize: 24,
            onSelected: (_) => onToggleHidden(),
            itemBuilder: (_) => [
              PopupMenuItem(
                value: 'toggle',
                child: Text(show ? 'Show in library' : 'Hide set'),
              ),
            ],
          ),
        ],
      ),
    );
  }
}

// ---------------------------------------------------------------------------
// Top-level error-mapping helpers
// ---------------------------------------------------------------------------
//
// [setsErrorMessage] is now defined in ../utils/error_mappers.dart and
// re-exported via the import above, keeping the screen layer free of the
// package:dio/dio.dart dependency (DIP fix).
