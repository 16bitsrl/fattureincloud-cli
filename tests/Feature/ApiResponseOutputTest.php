<?php

use App\Services\TokenStore;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\Http;
use Symfony\Component\Console\Output\BufferedOutput;

/**
 * A page of issued documents shaped like a real `--fieldset=detailed` answer:
 * accented text and HTML notes, the mix that used to make output take minutes.
 */
function largeDocumentPage(int $documents = 100): array
{
    $notes = str_repeat('Consegna c/o magazzino, pagamento entro 60 gg.<br /><strong>Attenzione</strong> perché <span>urgente</span><br />', 12);

    return [
        'current_page' => 1,
        'data' => array_map(fn (int $id) => [
            'id' => $id,
            'type' => 'invoice',
            'entity' => ['name' => 'Società Esempio S.p.A.', 'address_city' => 'Forlì'],
            'notes' => $notes,
            'items_list' => array_map(fn (int $line) => [
                'name' => "Articolo {$line} – più lungo",
                'description' => 'Descrizione dettagliata dell’articolo<br />con <b>dettagli</b> e €',
                'net_price' => 12.5 * $line,
            ], range(1, 15)),
        ], range(1, $documents)),
    ];
}

function runApiCommand(string $command, array $arguments): string
{
    $configDir = sys_get_temp_dir().'/fic-tests-'.bin2hex(random_bytes(6));
    mkdir($configDir, 0700, true);
    TokenStore::setConfigDir($configDir);
    TokenStore::save(['access_token' => 'test-token', 'client_id' => 'builtin-client']);

    $output = new BufferedOutput;
    expect(Artisan::call($command, $arguments, $output))->toBe(0);

    return $output->fetch();
}

it('prints a large list with HTML notes in a few seconds', function () {
    $page = largeDocumentPage();
    Http::fake(['*' => Http::response($page)]);

    $started = microtime(true);
    $printed = runApiCommand('api:list-issued-documents', ['--company-id' => 1, '--type' => 'invoice', '--minify' => true]);
    $elapsed = microtime(true) - $started;

    expect(json_decode($printed, true))->toBe(json_decode(json_encode($page), true))
        ->and($elapsed)->toBeLessThan(3.0);
});

it('prints response text that looks like console tags unchanged', function () {
    $page = ['data' => [['id' => 1, 'notes' => '<info>nota</info> <comment>x</comment> a \\<b\\> c <fg=red>rosso</>']]];
    Http::fake(['*' => Http::response($page)]);

    foreach ([['--minify' => true], ['--json' => true], ['--yaml' => true], []] as $format) {
        $printed = runApiCommand('api:list-clients', ['--company-id' => 1, ...$format]);

        expect($printed)->toContain('<info>nota</info> <comment>x</comment>')
            ->and($printed)->toContain('<fg=red>rosso</>');
    }

    expect(json_decode(runApiCommand('api:list-clients', ['--company-id' => 1, '--minify' => true]), true))->toBe($page);
});
