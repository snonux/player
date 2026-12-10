import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../providers/api_client_provider.dart';
import '../utils/error_mappers.dart';

/// Guided import of a server filesystem source, with explicit base and mode.
///
/// When the path exists in more than one readable music library the server
/// answers 409 with those libraries; the dialog then offers them as a
/// required choice and every later request names `library_id`. Editing the
/// path drops that choice.
class PlaylistImportDialog extends ConsumerStatefulWidget {
  const PlaylistImportDialog({super.key});
  @override
  ConsumerState<PlaylistImportDialog> createState() => _PlaylistImportState();
}

class _PlaylistImportState extends ConsumerState<PlaylistImportDialog> {
  final _path = TextEditingController();
  String _base = 'folder';
  bool _follow = false, _busy = false;
  Map<String, dynamic>? _preview;
  String? _error;
  // Libraries offered after an ambiguous-path 409 (null: no choice needed)
  // and the one the user picked.
  List<({int id, String name})>? _libraries;
  int? _libraryId;
  @override
  void dispose() {
    _path.dispose();
    super.dispose();
  }

  void _invalidate() => setState(() {
        _preview = null;
        _error = null;
      });

  void _pathChanged() => setState(() {
        _libraries = null;
        _libraryId = null;
        _preview = null;
        _error = null;
      });

  /// The libraries a 409 conflict lists, or null for any other failure.
  static List<({int id, String name})>? _conflictLibraries(Object error) {
    if (error is! DioException || error.response?.statusCode != 409) {
      return null;
    }
    final data = error.response?.data;
    final raw = data is Map ? data['libraries'] : null;
    if (raw is! List || raw.length < 2) return null;
    return [
      for (final lib in raw.whereType<Map>())
        if (lib['id'] is int)
          (id: lib['id'] as int, name: (lib['name'] as String?) ?? ''),
    ];
  }

  /// The server's own explanation when it sent one, else a generic message.
  static String _errorText(Object error) {
    final server = error is DioException ? serverErrorText(error) : null;
    return server ?? 'Could not import playlist. ${setsErrorMessage(error)}';
  }
  Future<void> _submit() async {
    if (_busy || _path.text.trim().isEmpty) return;
    final api = ref.read(apiClientProvider);
    final epoch = ref.read(credentialMutationQueueProvider).generation;
    final confirming = _preview != null;
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      final result = await api.importPlaylist({
        'path': _path.text.trim(),
        'base': _base,
        'follow': _follow,
        'preview': !confirming,
        'fingerprint': _preview?['fingerprint'] ?? '',
        if (_libraries != null && _libraryId != null) 'library_id': _libraryId,
      });
      if (!mounted ||
          !identical(api, ref.read(apiClientProvider)) ||
          epoch != ref.read(credentialMutationQueueProvider).generation) {
        return;
      }
      if (result['playlist'] != null) {
        Navigator.of(context)
            .pop((result['playlist'] as Map)['playlist_id'] as String);
        return;
      }
      setState(() => _preview = result);
    } catch (e) {
      if (mounted &&
          identical(api, ref.read(apiClientProvider)) &&
          epoch == ref.read(credentialMutationQueueProvider).generation) {
        setState(() {
          _preview = null;
          _error = _errorText(e);
          final libraries = _conflictLibraries(e);
          if (libraries != null) {
            _libraries = libraries;
            _libraryId = null;
          }
        });
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  /// The required library choice shown after an ambiguous-path 409. Keyed by
  /// the offered list so a new conflict starts without a stale selection.
  Widget _libraryChooser(List<({int id, String name})> libraries) =>
      DropdownButtonFormField<int>(
          key: ObjectKey(libraries),
          initialValue: _libraryId,
          isExpanded: true,
          hint: const Text('Choose a library'),
          decoration: const InputDecoration(labelText: 'Music library'),
          items: [
            for (final lib in libraries)
              DropdownMenuItem(
                  value: lib.id,
                  child: Text(
                      lib.name.isEmpty ? 'Library ${lib.id}' : lib.name,
                      overflow: TextOverflow.ellipsis))
          ],
          onChanged: _busy
              ? null
              : (value) {
                  _libraryId = value;
                  _invalidate();
                });

  @override
  Widget build(BuildContext context) {
    ref.listen(apiClientProvider, (previous, next) {
      if (previous != next && mounted) Navigator.of(context).pop();
    });
    final preview = _preview;
    return AlertDialog(
      title: const Text('Import M3U'),
      content: SizedBox(
          width: 440,
          child: SingleChildScrollView(
              child: Column(
                  mainAxisSize: MainAxisSize.min,
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                TextField(
                    controller: _path,
                    enabled: !_busy,
                    autofocus: true,
                    onChanged: (_) => _pathChanged(),
                    decoration: const InputDecoration(
                        labelText: 'Server library path',
                        hintText: 'Music/lists/trip.m3u8')),
                const Text(
                    'Choose a server file inside a set you can access. This does not upload a file from this device.'),
                const SizedBox(height: 16),
                DropdownButtonFormField<String>(
                    initialValue: _base,
                    isExpanded: true,
                    decoration:
                        const InputDecoration(labelText: 'Paths relative to'),
                    items: const [
                      DropdownMenuItem(
                          value: 'folder', child: Text('Playlist folder')),
                      DropdownMenuItem(
                          value: 'library',
                          child: Text('Library root (Player exports)'))
                    ],
                    onChanged: _busy
                        ? null
                        : (value) {
                            _base = value!;
                            _invalidate();
                          }),
                if (_libraries != null) _libraryChooser(_libraries!),
                SwitchListTile(
                    contentPadding: EdgeInsets.zero,
                    title: const Text('Follow source changes'),
                    value: _follow,
                    onChanged: _busy
                        ? null
                        : (value) {
                            _follow = value;
                            _invalidate();
                          }),
                const Text(
                    'One-time import is editable. Following replaces songs on library rescans and when the owner opens playlists; stop following to edit songs. Name, comment and sharing stay manual.'),
                if (_busy)
                  const Padding(
                      padding: EdgeInsets.all(16),
                      child: Text('Reading source…')),
                if (preview != null) ...[
                  const SizedBox(height: 16),
                  Text(preview['name'] as String,
                      style: Theme.of(context).textTheme.titleMedium),
                  Text(
                      '${preview['available']} songs · ${preview['unavailable']} unavailable · ${preview['rejected']} unsafe entries skipped.'),
                  if ((preview['unavailable_lines'] as List).isNotEmpty)
                    Text(
                        'Unavailable source lines: ${(preview['unavailable_lines'] as List).join(', ')}${(preview['unavailable'] as int) > (preview['unavailable_lines'] as List).length ? '…' : ''}. Missing and inaccessible songs are skipped.'),
                  Text(_follow
                      ? 'Ongoing sync: source changes replace this playlist’s songs.'
                      : 'One-time import: later source changes do not change this playlist.'),
                ],
                if (_error != null)
                  Semantics(
                      liveRegion: true,
                      child: Text(_error!,
                          style: TextStyle(
                              color: Theme.of(context).colorScheme.error))),
              ]))),
      actions: [
        TextButton(
            onPressed: () => Navigator.of(context).pop(),
            child: const Text('Cancel')),
        FilledButton(
            // An ambiguous path cannot be retried until a library is chosen.
            onPressed: _busy || (_libraries != null && _libraryId == null)
                ? null
                : _submit,
            child: Text(preview == null
                ? 'Preview import'
                : _follow
                    ? 'Import and follow'
                    : 'Import playlist'))
      ],
    );
  }
}
