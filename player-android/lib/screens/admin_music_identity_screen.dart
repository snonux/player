import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../models/models.dart';
import '../providers/api_client_provider.dart';
import '../utils/error_mappers.dart';
import '../widgets/state_views.dart';

/// Admin-only screen for ambiguous music identity conflicts.
///
/// Mirrors web Admin › Music identity: keep separate (safe) or merge into the
/// older song so playlists and history stay attached.
class AdminMusicIdentityScreen extends ConsumerStatefulWidget {
  const AdminMusicIdentityScreen({super.key});

  @override
  ConsumerState<AdminMusicIdentityScreen> createState() =>
      _AdminMusicIdentityScreenState();
}

class _AdminMusicIdentityScreenState
    extends ConsumerState<AdminMusicIdentityScreen> {
  List<MusicIdentityConflict>? _conflicts;
  String? _error;
  bool _isLoading = false;
  final Set<int> _busy = {};
  int _generation = 0;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) => _load());
  }

  Future<void> _load() async {
    if (!mounted) return;
    final generation = ++_generation;
    setState(() {
      _isLoading = true;
      _error = null;
    });
    try {
      final list =
          await ref.read(apiClientProvider).listMusicIdentityConflicts();
      if (!mounted || generation != _generation) return;
      setState(() {
        _conflicts = list;
        _isLoading = false;
      });
    } catch (e) {
      if (!mounted || generation != _generation) return;
      setState(() {
        _error = adminIdentityErrorMessage(e);
        _isLoading = false;
      });
    }
  }

  void _showError(String message) {
    if (!mounted) return;
    ScaffoldMessenger.of(context).showSnackBar(
      SnackBar(
        key: const Key('admin_identity_error_snackbar'),
        content: Text(message),
      ),
    );
  }

  Future<void> _resolve({
    required MusicIdentityConflict conflict,
    required String action,
    int? candidateMediaId,
  }) async {
    if (_busy.contains(conflict.id)) return;
    setState(() => _busy.add(conflict.id));
    try {
      await ref.read(apiClientProvider).resolveMusicIdentityConflict(
            conflictId: conflict.id,
            action: action,
            candidateMediaId: candidateMediaId,
          );
      if (!mounted) return;
      setState(() {
        _conflicts = [
          for (final item in _conflicts ?? const <MusicIdentityConflict>[])
            if (item.id != conflict.id) item,
        ];
        _busy.remove(conflict.id);
      });
      final messenger = ScaffoldMessenger.of(context);
      messenger.showSnackBar(SnackBar(
        content: Text(action == 'merge'
            ? 'Merged — playlists and history kept on the older song'
            : 'Kept separate'),
      ));
    } catch (e) {
      if (!mounted) return;
      setState(() => _busy.remove(conflict.id));
      _showError(adminIdentityErrorMessage(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(
        title: const Text('Music identity'),
        actions: [
          IconButton(
            key: const Key('admin_identity_refresh'),
            icon: const Icon(Icons.refresh),
            tooltip: 'Refresh',
            onPressed: _load,
          ),
        ],
      ),
      body: _buildBody(context),
    );
  }

  /// Merge action for one candidate. A candidate the server reports missing
  /// or in Trash gets a plain note instead of a button, as on the web admin:
  /// merging it would adopt a file the admin cannot see, and labeling the
  /// button with another file's path is the mistake this guards against.
  Widget _candidateAction(MusicIdentityConflict conflict,
      MusicIdentityCandidate candidate, int index, bool busy) {
    final id = candidate.mediaId;
    if (candidate.isMissing) {
      return ConstrainedBox(
        key: Key('admin_identity_missing_${conflict.id}_$id'),
        constraints: const BoxConstraints(minHeight: 48),
        child: Align(
          alignment: Alignment.centerLeft,
          widthFactor: 1,
          child: Text('Candidate ${index + 1} (#$id) is missing or in Trash'),
        ),
      );
    }
    // The visible "Merge → <path>" text is the button's accessible name;
    // FilledButton keeps the 48dp Material tap target.
    return FilledButton(
      key: Key('admin_identity_merge_${conflict.id}_$id'),
      onPressed: busy
          ? null
          : () => _resolve(
                conflict: conflict,
                action: 'merge',
                candidateMediaId: id,
              ),
      child: Text(
        'Merge → ${candidate.label}',
        overflow: TextOverflow.ellipsis,
      ),
    );
  }

  Widget _buildBody(BuildContext context) {
    if (_isLoading && _conflicts == null) {
      return const Center(
        key: Key('admin_identity_loading'),
        child: CircularProgressIndicator(),
      );
    }
    if (_error != null) {
      return ErrorRetryView(keyPrefix: 'admin_identity', message: _error!, onRetry: _load);
    }
    final conflicts = _conflicts ?? const <MusicIdentityConflict>[];
    return RefreshIndicator(
      onRefresh: _load,
      child: conflicts.isEmpty
          ? const EmptyStateView(icon: Icons.fingerprint_outlined, title: 'No identity conflicts', titleKey: Key('admin_identity_empty'), message: 'Moved songs keep playlists and history automatically. Only ambiguous matches appear here.')
          : ListView.separated(
              key: const Key('admin_identity_list'),
              itemCount: conflicts.length,
              separatorBuilder: (_, __) => const Divider(height: 1),
              itemBuilder: (_, index) {
                final conflict = conflicts[index];
                final busy = _busy.contains(conflict.id);
                final title = conflict.missingPath.isNotEmpty
                    ? conflict.missingPath
                    : '#${conflict.missingMediaId}';
                final candidates = conflict.candidates
                    .map((c) => c.isMissing ? '${c.label} (missing)' : c.label)
                    .join(', ');
                return ExpansionTile(
                  key: Key('admin_identity_tile_${conflict.id}'),
                  title:
                      Text(title, maxLines: 2, overflow: TextOverflow.ellipsis),
                  subtitle: Text(
                      '${conflict.candidateMediaIds.length} candidates · Review conflict'),
                  childrenPadding: const EdgeInsets.fromLTRB(16, 0, 16, 12),
                  expandedCrossAxisAlignment: CrossAxisAlignment.stretch,
                  children: [
                    SelectableText(title),
                    Text(
                      'Candidates: ${candidates.isEmpty ? 'unknown path' : candidates}',
                      style: Theme.of(context).textTheme.bodySmall,
                    ),
                    if (conflict.reason.isNotEmpty) ...[
                      const SizedBox(height: 4),
                      Text(
                        conflict.reason,
                        style: Theme.of(context).textTheme.bodySmall,
                      ),
                    ],
                    const SizedBox(height: 12),
                    Wrap(
                      spacing: 8,
                      runSpacing: 8,
                      children: [
                        OutlinedButton(
                          key: Key('admin_identity_keep_${conflict.id}'),
                          onPressed: busy
                              ? null
                              : () => _resolve(
                                    conflict: conflict,
                                    action: 'keep_separate',
                                  ),
                          child: const Text('Keep separate'),
                        ),
                        for (final (i, c) in conflict.candidates.indexed)
                          _candidateAction(conflict, c, i, busy),
                      ],
                    ),
                  ],
                );
              },
            ),
    );
  }
}
