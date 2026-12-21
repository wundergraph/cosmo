#!/usr/bin/env python3
"""Compares the engine with the TypeScript package on generated graphs: wall time, CPU time and peak memory.

usage: benchmark.py [--engine PATH] [--sizes 50,100,200,500] [--runs 5] [--limit SECONDS] [--output results.json]

Every number of the engine is that of its whole process: it starts, reads the JSON, parses the subgraphs, composes,
and writes the result to a file. The numbers of the TypeScript package leave out everything but the composition
for time and CPU, so they favor it. Its memory is the peak of its process, like the engine's.
Run it on an idle machine. Node comes from PATH.
"""
import argparse, json, os, signal, statistics, subprocess, sys, tempfile, time

HARNESS = os.path.dirname(os.path.abspath(__file__))
RELEASE = os.path.join(HARNESS, '../engine/bazel-bin/cli/cli.o3')


def measure(command, limit, stdout=subprocess.DEVNULL):
    """Runs a command and returns its exit status, wall time, CPU time and peak memory in MB."""
    # A process starts with the peak memory of the one that starts it. That of `time` is small, unlike Python's.
    with tempfile.NamedTemporaryFile('r') as peak:
        start = time.perf_counter()
        process = subprocess.Popen(['/usr/bin/time', '--quiet', '-f', '%M', '-o', peak.name, *command], stdout=stdout,
                                   stderr=subprocess.DEVNULL, start_new_session=True)
        while True:
            # Polling only matters for a run that could hit the limit, so a short one is waited for without it.
            pid, status, usage = os.wait4(process.pid, 0 if limit is None else os.WNOHANG)
            if pid:
                break
            if time.perf_counter() - start > limit:
                memory = resident(process.pid)
                # The process may have ended in the meantime, so it is gone or waits to be reaped.
                try:
                    os.killpg(process.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                os.wait4(process.pid, 0)
                process.returncode = -signal.SIGKILL
                return None, time.perf_counter() - start, 0, memory
            time.sleep(0.01)
        wall = time.perf_counter() - start
        process.returncode = status
        return status, wall, usage.ru_utime + usage.ru_stime, int(peak.read()) / 1024


def resident(parent):
    """The peak memory so far, in MB, of the process that `time` runs, or None if it can't be read."""
    try:
        with open(f'/proc/{parent}/task/{parent}/children') as children:
            child = children.read().split()[0]
        with open(f'/proc/{child}/status') as status:
            return next(int(line.split()[1]) for line in status if line.startswith('VmHWM')) / 1024
    except (OSError, IndexError, StopIteration):
        return None


def typescript(path, limit, times):
    with tempfile.TemporaryFile('w+') as output:
        command = ['node', '--max-old-space-size=48000', os.path.join(HARNESS, 'compose-once.mjs'), path, str(times)]
        status, wall, _, memory = measure(command, limit, output)
        if status is None:
            return {'stopped_after': wall, 'memory': memory}
        if status != 0:
            return {'failed_after': wall, 'memory': memory}
        output.seek(0)
        return {**json.load(output), 'memory': memory}


def medians(runs):
    return {key: statistics.median(run[key] for run in runs) for key in runs[0]}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--engine', default=RELEASE)
    parser.add_argument('--sizes', default='50,100,200,500')
    parser.add_argument('--runs', type=int, default=5)
    parser.add_argument('--limit', type=float, default=1800)
    parser.add_argument('--output')
    options = parser.parse_args()
    results = []
    with tempfile.TemporaryDirectory() as directory:
        for size in options.sizes.split(','):
            path = os.path.join(directory, f'{size}.jsonl')
            subprocess.run(['node', os.path.join(HARNESS, 'factory.mjs'), size, '1', path], check=True,
                           stdout=subprocess.DEVNULL)
            with open(path) as file:
                call = json.loads(file.readline())
            for is_complete in (False, True):
                call['options'] = {'disableResolvabilityValidation': not is_complete}
                with open(path, 'w') as file:
                    file.write(json.dumps(call) + '\n')
                runs = []
                for _ in range(max(options.runs, 10)):
                    status, wall, cpu, memory = measure(
                        [options.engine, path, os.path.join(directory, 'result.jsonl')], None)
                    if status != 0:
                        sys.exit(f'the engine failed at {size} subgraphs')
                    runs.append({'cpu': cpu, 'wall': wall, 'memory': memory})
                with open(os.path.join(directory, 'result.jsonl')) as file:
                    if not json.loads(file.readline())['success']:
                        sys.exit(f'the engine rejects the graph of {size} subgraphs')
                engine = medians(runs)
                cold = []
                for _ in range(options.runs):
                    one = typescript(path, options.limit, 1)
                    cold.append(one)
                    if 'first' not in one or one['first']['wall'] > 60:
                        break
                result = {'subgraphs': int(size), 'resolvability': is_complete, 'engine': engine}
                unfinished = [one for one in cold if 'first' not in one]
                if not unfinished:
                    first = medians([{**one['first'], 'memory': one['memory']} for one in cold])
                    result['typescript'] = first
                    if first['wall'] < 60:
                        warm = typescript(path, None, 5)
                        if 'best' in warm:
                            result['typescript_warm'] = warm['best']
                        else:
                            result['typescript_warm_failed'] = warm
                else:
                    result['typescript_unfinished'] = unfinished[0]
                results.append(result)
                report(result)
    if options.output:
        with open(options.output, 'w') as file:
            json.dump(results, file, indent=2)
            file.write('\n')


def report(result):
    engine = result['engine']
    checks = 'with' if result['resolvability'] else 'without'
    print(f"{result['subgraphs']} subgraphs, {checks} resolvability checks")
    line = '  {:<24}{:>10.3f} s wall {:>10.3f} s CPU {:>9.1f} MB'.format
    print(line('engine', engine['wall'], engine['cpu'], engine['memory']))
    if 'typescript_unfinished' in result:
        run = result['typescript_unfinished']
        seconds = run.get('stopped_after', run.get('failed_after'))
        memory = 'an unknown amount of' if run['memory'] is None else f"{run['memory']:.0f}"
        print(f"  TypeScript               no result after {seconds:.0f} s, with {memory} MB in use")
        return
    first = result['typescript']
    print(line('TypeScript', first['wall'], first['cpu'], first['memory']))
    warm = result.get('typescript_warm')
    if warm:
        print('  {:<24}{:>10.3f} s wall {:>10.3f} s CPU'.format('TypeScript, warmed up', warm['wall'], warm['cpu']))
    print(f"  {first['wall'] / engine['wall']:.0f} times as fast, {1 - engine['cpu'] / first['cpu']:.1%} less CPU, "
          f"{1 - engine['memory'] / first['memory']:.1%} less memory", flush=True)


main()
